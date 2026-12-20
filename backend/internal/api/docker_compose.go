// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"homelab-control/backend/internal/auth"
	"homelab-control/backend/internal/broker/proto"
	"homelab-control/backend/internal/brokerclient"
	"homelab-control/backend/internal/composeinfo"
	"homelab-control/backend/internal/dockerinfo"
)

// M12-2 Compose lifecycle, adoption and YAML/ENV editor (ADR 0017, ADR 0011,
// ADR 0008 Amendment 23; Proposed). hc-api has no Docker access and never
// reads a project file: every route is a broker op that dials the opt-in
// hc-docker-compose helper. Audit records name the endpoint, project, action,
// service, file and .env keys only; never file content, .env values or plan
// tokens.

// projectBody is every field the project routes accept; each route allows
// only its own subset.
type projectBody struct {
	Action  string            `json:"action,omitempty"`
	Service string            `json:"service,omitempty"`
	Key     string            `json:"key,omitempty"`
	File    string            `json:"file,omitempty"`
	Base    *string           `json:"base,omitempty"`
	Content *string           `json:"content,omitempty"`
	Set     map[string]string `json:"set,omitempty"`
	Unset   []string          `json:"unset,omitempty"`
	Token   string            `json:"token,omitempty"`
	Confirm string            `json:"confirm,omitempty"`
}

// projectArgs mirrors the broker's composeArgs.
type projectArgs struct {
	Endpoint string            `json:"endpoint"`
	Project  string            `json:"project"`
	Action   string            `json:"action,omitempty"`
	Service  string            `json:"service,omitempty"`
	Key      string            `json:"key,omitempty"`
	Edit     *composeinfo.Edit `json:"edit,omitempty"`
	Token    string            `json:"token,omitempty"`
	Confirm  string            `json:"confirm,omitempty"`
}

// composeEditMaxBody bounds an editor request: a 64 KiB compose file grows
// when JSON escapes it.
const composeEditMaxBody = 192 << 10

func composeEditPath(p string) bool {
	return strings.HasPrefix(p, "/api/v1/docker/endpoints/") && (strings.HasSuffix(p, "/edit/plan") || strings.HasSuffix(p, "/edit/apply"))
}

func (b projectBody) has(fields ...string) bool {
	set := map[string]bool{"action": b.Action != "", "service": b.Service != "", "key": b.Key != "", "file": b.File != "", "base": b.Base != nil,
		"content": b.Content != nil, "set": b.Set != nil, "unset": b.Unset != nil, "token": b.Token != "", "confirm": b.Confirm != ""}
	allowed := map[string]bool{}
	for _, f := range fields {
		allowed[f] = true
	}
	for f, present := range set {
		if present && !allowed[f] {
			return false
		}
	}
	return true
}

// projectTarget validates the path's endpoint and project.
func projectTarget(w http.ResponseWriter, r *http.Request) (string, string, bool) {
	id, project := r.PathValue("id"), r.PathValue("project")
	if !dockerinfo.ValidID(id) {
		writeError(w, http.StatusBadRequest, "bad_request", "Endpoint id must be lower-case letters, digits, - and _ (at most 32 characters).")
		return "", "", false
	}
	if !composeinfo.ValidProject(project) {
		writeError(w, http.StatusBadRequest, "bad_request", "Project name must be lower-case letters, digits, - and _ (at most 63 characters).")
		return "", "", false
	}
	return id, project, true
}

func projectAudit(id, project string, a projectArgs) string {
	s := "endpoint=" + id + " project=" + project
	if a.Action != "" {
		s += " action=" + a.Action
	}
	if a.Service != "" {
		s += " service=" + a.Service
	}
	if a.Key != "" {
		s += " key=" + a.Key
	}
	if a.Edit != nil {
		s += " file=" + a.Edit.File
		if a.Edit.File == composeinfo.EnvFile {
			keys := make([]string, 0, len(a.Edit.Set)+len(a.Edit.Unset))
			for k := range a.Edit.Set {
				keys = append(keys, k)
			}
			keys = append(keys, a.Edit.Unset...)
			s += " keys=" + strings.Join(sortStrings(keys), ",")
		}
	}
	return s
}

func sortStrings(s []string) []string {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
	return s
}

// projectValidate checks the arguments the way the helper will, so a bad
// request is answered without a broker call.
func projectValidate(kind, mode string, a projectArgs) error {
	req := composeinfo.Request{Version: composeinfo.ProtocolVersion, Kind: kind, Mode: mode, Endpoint: a.Endpoint, Project: a.Project,
		Action: a.Action, Service: a.Service, Key: a.Key, Edit: a.Edit, Confirm: a.Confirm}
	switch kind {
	case composeinfo.KindDestroy:
		req.Action = composeinfo.ActionDownVolumes
	case composeinfo.KindAdopt:
		req.Action = composeinfo.ActionAdopt
	case composeinfo.KindEdit:
		req.Action = composeinfo.ActionEdit
	}
	if mode == composeinfo.ModeApply {
		req.Digest = strings.Repeat("0", 64)
	}
	return req.Validate()
}

// handleDockerProjectSource opens a project in the editor: compose files and
// .env with every value masked.
func (s *Server) handleDockerProjectSource(w http.ResponseWriter, r *http.Request, sess *auth.Session, _ string) {
	if !s.dockerGET(w, r, sess) {
		return
	}
	id, project, ok := projectTarget(w, r)
	if !ok {
		return
	}
	a := projectArgs{Endpoint: id, Project: project}
	var out composeinfo.SourceView
	if err := s.broker.CallWithArgs(r.Context(), "docker.project.source", a, actorFor(sess), &out); err != nil {
		_ = s.auditLog("docker.project.source", sess.Username, r, errCode(err), projectAudit(id, project, a))
		writeOpError(w, err)
		return
	}
	outcome := "returned"
	if out.Refused != "" {
		outcome = "refused"
	}
	if err := s.auditLog("docker.project.source", sess.Username, r, outcome, projectAudit(id, project, a)); err != nil {
		writeError(w, http.StatusServiceUnavailable, "audit_unavailable", dockerAuditFailed)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// handleDockerProjectReveal returns one .env value after a step-up. The
// audit names the key, never the value.
func (s *Server) handleDockerProjectReveal(w http.ResponseWriter, r *http.Request, sess *auth.Session, _ string) {
	id, project, ok := projectTarget(w, r)
	if !ok {
		return
	}
	var b projectBody
	if !decodeStrict(w, r, &b) {
		return
	}
	a := projectArgs{Endpoint: id, Project: project, Key: b.Key}
	if !b.has("key") || projectValidate(composeinfo.KindReveal, composeinfo.ModeRead, a) != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "the body is {\"key\": \"<variable name>\"}")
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
	if err := s.auditLog("docker.project.reveal", sess.Username, r, "requested", projectAudit(id, project, a)); err != nil {
		writeError(w, http.StatusServiceUnavailable, "audit_unavailable", "The audit log cannot be written, so the value is not revealed.")
		return
	}
	var out composeinfo.RevealView
	if err := s.broker.CallWithArgs(r.Context(), "docker.project.reveal", a, actor, &out); err != nil {
		_ = s.auditLog("docker.project.reveal", sess.Username, r, errCode(err), projectAudit(id, project, a))
		writeOpError(w, err)
		return
	}
	_ = s.auditLog("docker.project.reveal", sess.Username, r, "revealed", projectAudit(id, project, a))
	writeJSON(w, http.StatusOK, out)
}

// projectRoute describes one plan/apply route pair.
type projectRoute struct {
	kind  string
	plan  []string // body fields a review accepts
	apply []string // body fields an apply accepts
	slow  bool     // apply may run longer than the server's write timeout
}

var projectRoutes = map[string]projectRoute{
	composeinfo.KindLifecycle: {kind: composeinfo.KindLifecycle, plan: []string{"action", "service"}, apply: []string{"action", "service", "token"}, slow: true},
	composeinfo.KindDestroy:   {kind: composeinfo.KindDestroy, plan: nil, apply: []string{"token", "confirm"}, slow: true},
	composeinfo.KindAdopt:     {kind: composeinfo.KindAdopt, plan: nil, apply: []string{"token"}},
	composeinfo.KindEdit:      {kind: composeinfo.KindEdit, plan: []string{"file", "base", "content", "set", "unset"}, apply: []string{"file", "base", "content", "set", "unset", "token"}},
}

func (b projectBody) args(id, project string) projectArgs {
	a := projectArgs{Endpoint: id, Project: project, Action: b.Action, Service: b.Service, Token: b.Token, Confirm: b.Confirm}
	if b.File != "" || b.Base != nil || b.Content != nil || b.Set != nil || b.Unset != nil {
		e := &composeinfo.Edit{File: b.File, Content: b.Content, Set: b.Set, Unset: b.Unset}
		if b.Base != nil {
			e.Base = *b.Base
		}
		a.Edit = e
	}
	return a
}

// fitsBroker reports whether the broker frame can carry the arguments.
func fitsBroker(a projectArgs) bool {
	b, err := json.Marshal(a)
	return err == nil && len(b) < proto.MaxRequest-4096
}

func (s *Server) composePlanHandler(kind string) ctxHandler {
	rt := projectRoutes[kind]
	op := "docker.project." + kind + ".plan"
	return func(w http.ResponseWriter, r *http.Request, sess *auth.Session, _ string) {
		id, project, ok := projectTarget(w, r)
		if !ok {
			return
		}
		var b projectBody
		if !decodeStrict(w, r, &b) {
			return
		}
		a := b.args(id, project)
		if !b.has(rt.plan...) {
			writeError(w, http.StatusBadRequest, "bad_request", "unexpected field for this review (a review takes no token or confirmation)")
			return
		}
		if err := projectValidate(kind, composeinfo.ModeReview, a); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		if !fitsBroker(a) {
			writeError(w, http.StatusRequestEntityTooLarge, "too_large", "The change is too large to review.")
			return
		}
		if s.broker == nil {
			brokerError(w, brokerclient.ErrUnavailable)
			return
		}
		var out composeinfo.PlanView
		if err := s.broker.CallWithArgs(r.Context(), op, a, actorFor(sess), &out); err != nil {
			_ = s.auditLog(op, sess.Username, r, errCode(err), projectAudit(id, project, a))
			writeOpError(w, err)
			return
		}
		outcome := "reviewed"
		if out.Token == "" {
			outcome = "refused"
		}
		if err := s.auditLog(op, sess.Username, r, outcome, projectAudit(id, project, a)+" risk="+out.Risk); err != nil {
			writeError(w, http.StatusServiceUnavailable, "audit_unavailable", "The audit log cannot be written, so the plan cannot be reviewed.")
			return
		}
		writeJSON(w, http.StatusOK, out)
	}
}

func (s *Server) composeApplyHandler(kind string) ctxHandler {
	rt := projectRoutes[kind]
	op := "docker.project." + kind + ".apply"
	return func(w http.ResponseWriter, r *http.Request, sess *auth.Session, _ string) {
		id, project, ok := projectTarget(w, r)
		if !ok {
			return
		}
		var b projectBody
		if !decodeStrict(w, r, &b) {
			return
		}
		a := b.args(id, project)
		if !b.has(rt.apply...) || len(b.Token) > 2048 || !planTokenRE.MatchString(b.Token) {
			writeError(w, http.StatusBadRequest, "bad_request", "the reviewed request and its plan token are required")
			return
		}
		if kind == composeinfo.KindDestroy && (b.Confirm == "" || len(b.Confirm) > 128) {
			writeError(w, http.StatusBadRequest, "bad_request", "type the project name to confirm that its volumes are deleted")
			return
		}
		if err := projectValidate(kind, composeinfo.ModeApply, a); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		if !fitsBroker(a) {
			writeError(w, http.StatusRequestEntityTooLarge, "too_large", "The change is too large.")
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
		detail := projectAudit(id, project, a) + " req=" + actor.RequestID
		if err := s.auditLog(op, sess.Username, r, "requested", detail); err != nil {
			writeError(w, http.StatusServiceUnavailable, "audit_unavailable", "The audit log cannot be written, so nothing was run.")
			return
		}
		if rt.slow {
			// pull and up may take minutes: the broker allows 12 minutes.
			_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(14 * time.Minute))
		}
		var out composeinfo.ApplyView
		err := s.broker.CallWithArgs(context.WithoutCancel(r.Context()), op, a, actor, &out)
		if err != nil {
			var pe *proto.Error
			if !errors.As(err, &pe) {
				_ = s.auditLog(op, sess.Username, r, "outcome_unknown", detail)
				writeError(w, http.StatusBadGateway, "outcome_unknown", "The privileged helper did not return a result, so the operation may have run. Check the project before trying again.")
				return
			}
			_ = s.auditLog(op, sess.Username, r, errCode(err), detail)
			writeOpError(w, err)
			return
		}
		_ = s.auditLog(op, sess.Username, r, out.Outcome, projectAudit(id, project, a)+" op="+out.OperationID)
		writeJSON(w, http.StatusOK, out)
	}
}
