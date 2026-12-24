// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"

	"homelab-control/backend/internal/auth"
	"homelab-control/backend/internal/broker/proto"
	"homelab-control/backend/internal/broker/types"
	"homelab-control/backend/internal/brokerclient"
)

// POST /api/v1/storage/mount/{plan,apply} and /api/v1/storage/unmount/{plan,apply}:
// a persistent ext4 mount under /mnt or /srv, and its removal (scope
// storage.mount). The broker and hc-storage-apply validate everything; these
// handlers decode strictly, audit, pass the step-up time and map errors.

type mountRequest struct {
	ByID          string   `json:"by_id"`
	IdentityKind  string   `json:"identity_kind"`
	IdentityValue string   `json:"identity_value"`
	Path          string   `json:"path"`
	ReadOnly      bool     `json:"read_only"`
	Confirm       []string `json:"confirm"`
	Token         string   `json:"token"`
}

type unmountRequest struct {
	Path    string   `json:"path"`
	Confirm []string `json:"confirm"`
	Token   string   `json:"token"`
}

// auditMountPathRE keeps an unvalidated path out of the audit log; the broker
// and the helper enforce the real rule (storageapply.ValidMountPath).
var auditMountPathRE = regexp.MustCompile(`^/(mnt|srv)(/[A-Za-z0-9][A-Za-z0-9._-]{0,63}){1,3}$`)

func mountPathAudit(path string) string {
	if !auditMountPathRE.MatchString(path) {
		return "path=invalid"
	}
	return "path=" + path
}

// mountCall is one storage-apply endpoint: mount, unmount or LVM create.
type mountCall struct {
	op, noun string // broker op; what the user is told was not done
	subject  string // what may or may not have changed
	check    string // how to check it when the outcome is unknown
	audit    string // validated audit text
	token    string
	args     map[string]any
}

func (s *Server) mountPlan(w http.ResponseWriter, r *http.Request, sess *auth.Session, c mountCall) {
	if c.token != "" {
		writeError(w, http.StatusBadRequest, "bad_request", "a plan does not take a token")
		return
	}
	if s.broker == nil {
		brokerError(w, brokerclient.ErrUnavailable)
		return
	}
	// The broker's plan (types.StorageMountPlan or types.LVMCreatePlan) is
	// passed through; only its risk is read for the audit line.
	var raw json.RawMessage
	err := s.broker.CallWithArgs(r.Context(), c.op, c.args, actorFor(sess), &raw)
	if err != nil {
		s.auditLog(c.op, sess.Username, r, errCode(err), c.audit)
		writeOpError(w, err)
		return
	}
	var plan struct {
		Risk string `json:"risk"`
	}
	if json.Unmarshal(raw, &plan) != nil || !auditRiskRE.MatchString(plan.Risk) {
		writeError(w, http.StatusBadGateway, "bad_gateway", "The privileged helper returned an unexpected plan.")
		return
	}
	if aerr := s.auditLog(c.op, sess.Username, r, "success", c.audit+" risk="+plan.Risk); aerr != nil {
		writeError(w, http.StatusServiceUnavailable, "audit_unavailable", "The audit log cannot be written, so the change cannot be reviewed.")
		return
	}
	writeJSON(w, http.StatusOK, raw)
}

var auditRiskRE = regexp.MustCompile(`^[a-z]{1,16}$`)

func (s *Server) mountApply(w http.ResponseWriter, r *http.Request, sess *auth.Session, c mountCall) {
	if len(c.token) > 2048 || !planTokenRE.MatchString(c.token) {
		writeError(w, http.StatusBadRequest, "bad_request", "the plan token is missing or malformed")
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
	audit := c.audit
	if aerr := s.auditLog(c.op, sess.Username, r, "requested", audit+" req="+actor.RequestID); aerr != nil {
		writeError(w, http.StatusServiceUnavailable, "audit_unavailable", "The audit log cannot be written, so nothing was "+c.noun+".")
		return
	}
	c.args["token"] = c.token
	var out types.StorageMountOutcome
	brokerWriteDeadline(w, c.op)
	err := s.broker.CallWithArgs(context.WithoutCancel(r.Context()), c.op, c.args, actor, &out)
	if err != nil {
		var pe *proto.Error
		if !errors.Is(err, brokerclient.ErrNotSent) && !errors.As(err, &pe) {
			s.auditLog(c.op, sess.Username, r, "outcome_unknown", audit+" req="+actor.RequestID)
			writeError(w, http.StatusBadGateway, "outcome_unknown", "The privileged helper did not return a result, so "+c.subject+" may or may not have been "+c.noun+". "+c.check)
			return
		}
		s.auditLog(c.op, sess.Username, r, errCode(err), audit+" req="+actor.RequestID)
		writeOpError(w, err)
		return
	}
	s.auditLog(c.op, sess.Username, r, out.Outcome, audit+" op="+out.OperationID)
	writeJSON(w, http.StatusOK, out)
}

func (req mountRequest) call(op string) mountCall {
	return mountCall{op: op, noun: "mounted", subject: req.Path, check: fstabCheck, audit: mountPathAudit(req.Path), token: req.Token, args: map[string]any{
		"by_id": req.ByID, "identity_kind": req.IdentityKind, "identity_value": req.IdentityValue,
		"path": req.Path, "read_only": req.ReadOnly, "confirm": req.Confirm,
	}}
}

const fstabCheck = "Check it with findmnt and /etc/fstab before trying again."

func (req unmountRequest) call(op string) mountCall {
	return mountCall{op: op, noun: "unmounted", subject: req.Path, check: fstabCheck, audit: mountPathAudit(req.Path), token: req.Token,
		args: map[string]any{"path": req.Path, "confirm": req.Confirm}}
}

func (s *Server) handleMountPlan(w http.ResponseWriter, r *http.Request, sess *auth.Session, _ string) {
	var req mountRequest
	if decodeStrict(w, r, &req) {
		s.mountPlan(w, r, sess, req.call("storage.mount.plan"))
	}
}

func (s *Server) handleMountApply(w http.ResponseWriter, r *http.Request, sess *auth.Session, _ string) {
	var req mountRequest
	if decodeStrict(w, r, &req) {
		s.mountApply(w, r, sess, req.call("storage.mount.apply"))
	}
}

func (s *Server) handleUnmountPlan(w http.ResponseWriter, r *http.Request, sess *auth.Session, _ string) {
	var req unmountRequest
	if decodeStrict(w, r, &req) {
		s.mountPlan(w, r, sess, req.call("storage.unmount.plan"))
	}
}

func (s *Server) handleUnmountApply(w http.ResponseWriter, r *http.Request, sess *auth.Session, _ string) {
	var req unmountRequest
	if decodeStrict(w, r, &req) {
		s.mountApply(w, r, sess, req.call("storage.unmount.apply"))
	}
}
