// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"homelab-control/backend/internal/auth"
	"homelab-control/backend/internal/broker/proto"
	"homelab-control/backend/internal/brokerclient"
	"homelab-control/backend/internal/dockerinstall"
)

// M12-2a: install Docker from Docker's apt repository (fallback: the
// distribution's packages). The status is a docker.read view; the source and
// package steps are plan/apply pairs that need docker.install and, to apply,
// a password re-entry. hc-api only forwards: the broker reviews, journals and
// runs the closed templates.

type dockerInstallBody struct {
	Source  string   `json:"source"`
	Targets []string `json:"targets,omitempty"`
	Token   string   `json:"token,omitempty"`
	Confirm string   `json:"confirm,omitempty"`
}

func dockerInstallDetail(b dockerInstallBody) string {
	d := "source=" + b.Source
	if len(b.Targets) > 0 {
		d += " targets=" + strings.Join(b.Targets, ",")
	}
	return d
}

func validDockerInstallBody(w http.ResponseWriter, b dockerInstallBody, apply, packages bool) bool {
	if b.Source != dockerinstall.SourceDocker && b.Source != dockerinstall.SourceDistro {
		writeError(w, http.StatusBadRequest, "bad_request", "source must be \"docker\" or \"distro\"")
		return false
	}
	if len(b.Targets) > 8 || len(b.Confirm) > 64 {
		writeError(w, http.StatusBadRequest, "bad_request", "too many targets or too long a confirmation")
		return false
	}
	for _, t := range b.Targets {
		if !dockerinstall.ValidTarget(t) {
			writeError(w, http.StatusBadRequest, "bad_request", "targets must be name=version of the reviewed Docker packages")
			return false
		}
	}
	if !apply {
		if b.Token != "" || b.Confirm != "" || len(b.Targets) > 0 {
			writeError(w, http.StatusBadRequest, "bad_request", "a plan request takes only the source")
			return false
		}
		return true
	}
	if len(b.Token) > 2048 || !planTokenRE.MatchString(b.Token) {
		writeError(w, http.StatusBadRequest, "bad_request", "the plan token is missing or malformed")
		return false
	}
	if !packages && (len(b.Targets) > 0 || b.Confirm != "") {
		writeError(w, http.StatusBadRequest, "bad_request", "the source step takes only the source and the token")
		return false
	}
	if packages && len(b.Targets) == 0 {
		writeError(w, http.StatusBadRequest, "bad_request", "the reviewed targets are required")
		return false
	}
	return true
}

func (s *Server) handleDockerInstallStatus(w http.ResponseWriter, r *http.Request, sess *auth.Session, _ string) {
	if !s.dockerGET(w, r, sess) {
		return
	}
	var out dockerinstall.Status
	if err := s.broker.Call(r.Context(), "docker.install.status", actorFor(sess), &out); err != nil {
		_ = s.auditLog("docker.install.status", sess.Username, r, errCode(err), "")
		writeOpError(w, err)
		return
	}
	if out.Next == "" || (out.Source.State != dockerinstall.SourceAbsent && out.Source.State != dockerinstall.SourceMatching && out.Source.State != dockerinstall.SourceMismatch) {
		writeError(w, http.StatusBadGateway, "broker_error", "Unexpected response from the privileged helper.")
		return
	}
	if err := s.auditLog("docker.install.status", sess.Username, r, "returned", "engine="+out.Engine+" source="+out.Source.State+" next="+out.Next); err != nil {
		writeError(w, http.StatusServiceUnavailable, "audit_unavailable", dockerAuditFailed)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) dockerInstallPlan(w http.ResponseWriter, r *http.Request, sess *auth.Session, op string, out any, packages bool) {
	var b dockerInstallBody
	if !decodeStrict(w, r, &b) || !validDockerInstallBody(w, b, false, packages) {
		return
	}
	if s.broker == nil {
		brokerError(w, brokerclient.ErrUnavailable)
		return
	}
	if err := s.broker.CallWithArgs(r.Context(), op, map[string]string{"source": b.Source}, actorFor(sess), out); err != nil {
		_ = s.auditLog(op, sess.Username, r, errCode(err), dockerInstallDetail(b))
		writeOpError(w, err)
		return
	}
	if err := s.auditLog(op, sess.Username, r, "planned", dockerInstallDetail(b)); err != nil {
		writeError(w, http.StatusServiceUnavailable, "audit_unavailable", "The audit log cannot be written, so the plan cannot be returned.")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleDockerSourcePlan(w http.ResponseWriter, r *http.Request, sess *auth.Session, _ string) {
	s.dockerInstallPlan(w, r, sess, "docker.install.source.plan", &dockerinstall.SourcePlan{}, false)
}

func (s *Server) handleDockerPackagesPlan(w http.ResponseWriter, r *http.Request, sess *auth.Session, _ string) {
	s.dockerInstallPlan(w, r, sess, "docker.install.packages.plan", &dockerinstall.PackagesPlan{}, true)
}

// dockerInstallApply audits the request before the broker runs anything, and
// the outcome after. The broker call is not cancelled when the client goes
// away: the broker's journal stays authoritative.
func (s *Server) dockerInstallApply(w http.ResponseWriter, r *http.Request, sess *auth.Session, op string, packages bool) {
	var b dockerInstallBody
	if !decodeStrict(w, r, &b) || !validDockerInstallBody(w, b, true, packages) {
		return
	}
	if s.broker == nil {
		brokerError(w, brokerclient.ErrUnavailable)
		return
	}
	actor := actorFor(sess)
	if at, stepped := s.stepups.At(sess.Key, sess.Username); stepped {
		actor.StepUpAt = at.Unix()
	}
	detail := dockerInstallDetail(b)
	if err := s.auditLog(op, sess.Username, r, "requested", detail+" req="+actor.RequestID); err != nil {
		writeError(w, http.StatusServiceUnavailable, "audit_unavailable", "The audit log cannot be written, so nothing was changed.")
		return
	}
	// An install can take minutes: keep the response writable past the
	// server's default write timeout.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(30 * time.Minute))
	args := map[string]any{"source": b.Source, "token": b.Token}
	if packages {
		args["targets"] = b.Targets
		if b.Confirm != "" {
			args["confirm"] = b.Confirm
		}
	}
	var out dockerinstall.Outcome
	err := s.broker.CallWithArgs(context.WithoutCancel(r.Context()), op, args, actor, &out)
	if err != nil {
		var pe *proto.Error
		if !errors.As(err, &pe) {
			_ = s.auditLog(op, sess.Username, r, "outcome_unknown", detail+" req="+actor.RequestID)
			writeError(w, http.StatusBadGateway, "outcome_unknown", "The broker did not return a result, so the step may or may not have run. Check the Docker install status before trying again.")
			return
		}
		_ = s.auditLog(op, sess.Username, r, errCode(err), detail+" req="+actor.RequestID)
		writeOpError(w, err)
		return
	}
	_ = s.auditLog(op, sess.Username, r, out.Outcome, detail+" op="+out.OperationID)
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleDockerSourceApply(w http.ResponseWriter, r *http.Request, sess *auth.Session, _ string) {
	s.dockerInstallApply(w, r, sess, "docker.install.source.apply", false)
}

func (s *Server) handleDockerPackagesApply(w http.ResponseWriter, r *http.Request, sess *auth.Session, _ string) {
	s.dockerInstallApply(w, r, sess, "docker.install.packages.apply", true)
}
