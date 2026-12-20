// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"

	"homelab-control/backend/internal/broker/proto"
	. "homelab-control/backend/internal/broker/types"
	"homelab-control/backend/internal/broker/writes"
	"homelab-control/backend/internal/composeinfo"
)

// M12-2 Compose lifecycle, adoption and editor (ADR 0017, ADR 0008 Amendment
// 23, ADR 0011; Proposed). The broker holds no Docker access and never writes
// a project file: hc-docker-compose resolves the project afresh on every call
// and runs only closed docker compose templates. The broker binds a review to
// a plan token over the helper's digest, checks step-up for disruptive and
// destructive actions, takes the per-project lock and journals the outcome.

// composeSock is the helper socket; tests point it elsewhere.
var composeSock = "/run/homelab-control/docker-compose.sock"

// Op names per kind (plan and apply share the prefix).
var composeOpName = map[string]string{
	composeinfo.KindLifecycle: "docker.project.lifecycle",
	composeinfo.KindDestroy:   "docker.project.destroy",
	composeinfo.KindAdopt:     "docker.project.adopt",
	composeinfo.KindEdit:      "docker.project.edit",
}

// composeArgs is what hc-api sends. Each op accepts only its own fields.
type composeArgs struct {
	Endpoint string            `json:"endpoint"`
	Project  string            `json:"project"`
	Action   string            `json:"action,omitempty"`
	Service  string            `json:"service,omitempty"`
	Key      string            `json:"key,omitempty"`
	Edit     *composeinfo.Edit `json:"edit,omitempty"`
	Token    string            `json:"token,omitempty"`
	Confirm  string            `json:"confirm,omitempty"`
}

func composeBad(msg string) error { return &proto.Error{Code: proto.CodeBadRequest, Message: msg} }

// decodeCompose builds the helper request for kind and mode from the args.
func decodeCompose(raw json.RawMessage, kind, mode string) (composeArgs, composeinfo.Request, error) {
	var a composeArgs
	if err := proto.DecodeArgs(raw, &a); err != nil {
		return a, composeinfo.Request{}, composeBad("arguments must be endpoint, project and the fields of this operation")
	}
	req := composeinfo.Request{Version: composeinfo.ProtocolVersion, Kind: kind, Mode: mode, Endpoint: a.Endpoint, Project: a.Project,
		Action: a.Action, Service: a.Service, Key: a.Key, Edit: a.Edit, Confirm: a.Confirm}
	switch kind {
	case composeinfo.KindDestroy:
		if a.Action != "" {
			return a, req, composeBad("destroy takes no action")
		}
		req.Action = composeinfo.ActionDownVolumes
	case composeinfo.KindAdopt:
		if a.Action != "" {
			return a, req, composeBad("adopt takes no action")
		}
		req.Action = composeinfo.ActionAdopt
	case composeinfo.KindEdit:
		if a.Action != "" {
			return a, req, composeBad("edit takes no action")
		}
		req.Action = composeinfo.ActionEdit
	}
	if mode == composeinfo.ModeApply {
		if a.Token == "" {
			return a, req, composeBad("the plan token is required")
		}
		// The digest comes from the token, not the caller; a placeholder
		// passes shape validation here and is replaced after Consume.
		req.Digest = strings.Repeat("0", 64)
		if kind == composeinfo.KindDestroy && a.Confirm == "" {
			return a, req, composeBad("type the project name to confirm that its volumes are deleted")
		}
	} else if a.Token != "" || a.Confirm != "" {
		return a, req, composeBad("a review takes no token or confirmation")
	}
	if err := req.Validate(); err != nil {
		return a, req, composeBad(err.Error())
	}
	return a, req, nil
}

func composeTarget(r composeinfo.Request) string {
	t := r.Endpoint + "/" + r.Project + ":" + r.Action
	if r.Service != "" {
		t += ":" + r.Service
	}
	if r.Edit != nil {
		t += ":" + r.Edit.File
	}
	return t
}

func composeLock(r composeinfo.Request) string {
	return "docker-project:" + r.Endpoint + "/" + r.Project
}

// composeAuditArgs records endpoint, project, action, service and edited
// file; never content, values or tokens.
func composeAuditArgs(raw json.RawMessage) string {
	var a composeArgs
	if proto.DecodeArgs(raw, &a) != nil || !composeinfo.ValidEndpoint(a.Endpoint) || !composeinfo.ValidProject(a.Project) {
		return "invalid args"
	}
	s := "endpoint=" + a.Endpoint + " project=" + a.Project
	if composeinfo.LifecycleAction(a.Action) {
		s += " action=" + a.Action
	}
	if composeinfo.ValidService(a.Service) {
		s += " service=" + a.Service
	}
	if composeinfo.ValidEnvKey(a.Key) {
		s += " key=" + a.Key
	}
	if a.Edit != nil && (a.Edit.File == composeinfo.EnvFile || composeinfo.ValidRelFile(a.Edit.File)) {
		s += " file=" + a.Edit.File
	}
	return s
}

func (env *Env) callCompose(ctx context.Context, req composeinfo.Request) (composeinfo.Result, error) {
	if env.ComposeHelper != nil {
		return env.ComposeHelper(ctx, req)
	}
	var zero composeinfo.Result
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", composeSock)
	if err != nil {
		return zero, err
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	body, err := json.Marshal(req)
	if err != nil {
		return zero, err
	}
	if _, err := conn.Write(append(body, '\n')); err != nil {
		return zero, err
	}
	if uc, ok := conn.(*net.UnixConn); ok {
		_ = uc.CloseWrite()
	}
	b, err := io.ReadAll(io.LimitReader(conn, proto.MaxResponse-64<<10+1))
	if err != nil {
		return zero, err
	}
	if len(b) > proto.MaxResponse-64<<10 {
		return zero, errors.New("helper answer too large")
	}
	var res composeinfo.Result
	if err := json.Unmarshal(b, &res); err != nil {
		return zero, err
	}
	if res.Version != composeinfo.ProtocolVersion {
		return zero, errors.New("helper protocol")
	}
	return res, nil
}

const composeHelperDown = "the Docker Compose helper (homelab-control-docker-compose.socket) is not enabled or did not answer; see the Docker module documentation"

// validProjectResult re-checks what the broker passes on.
func validProjectResult(p *composeinfo.Project, req composeinfo.Request) bool {
	return p == nil || (p.Endpoint == req.Endpoint && p.Name == req.Project && len(p.Files) <= composeinfo.MaxFiles+1)
}

func requireSession(env *Env) error {
	if env.Actor.User == "" || env.Actor.Session == "" {
		return &proto.Error{Code: proto.CodeForbidden, Message: "this operation must be requested from an authenticated session"}
	}
	return nil
}

func dockerProjectSource(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
	_, req, err := decodeCompose(raw, composeinfo.KindSource, composeinfo.ModeRead)
	if err != nil {
		return nil, err
	}
	cctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	res, err := env.callCompose(cctx, req)
	if err != nil {
		return nil, &proto.Error{Code: proto.CodeUnavailable, Message: composeHelperDown}
	}
	if res.NotFound {
		return nil, &proto.Error{Code: proto.CodeNotFound, Message: res.Refused}
	}
	if !validProjectResult(res.Project, req) {
		return nil, &proto.Error{Code: proto.CodeInternal, Message: "unexpected helper answer"}
	}
	return composeinfo.SourceView{Project: res.Project, Source: res.Source, Refused: res.Refused}, nil
}

// dockerProjectReveal returns one .env value. It needs a step-up within the
// window, like a disruptive apply; the value is never journaled or audited.
func dockerProjectReveal(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
	_, req, err := decodeCompose(raw, composeinfo.KindReveal, composeinfo.ModeRead)
	if err != nil {
		return nil, err
	}
	if err := requireSession(env); err != nil {
		return nil, err
	}
	now := time.Now()
	if env.Writes != nil {
		now = env.Writes.Now()
	}
	at := time.Unix(env.Actor.StepUpAt, 0)
	if env.Actor.StepUpAt <= 0 || at.After(now.Add(5*time.Second)) || now.Sub(at) > writes.StepUpWindow {
		return nil, &proto.Error{Code: proto.CodeStepUpRequired, Message: "re-enter your password to reveal a .env value"}
	}
	cctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	res, err := env.callCompose(cctx, req)
	if err != nil {
		return nil, &proto.Error{Code: proto.CodeUnavailable, Message: composeHelperDown}
	}
	switch {
	case res.NotFound:
		return nil, &proto.Error{Code: proto.CodeNotFound, Message: res.Refused}
	case res.Refused != "" || res.Value == nil:
		return nil, &proto.Error{Code: proto.CodeConflict, Message: res.Refused}
	}
	return composeinfo.RevealView{Key: req.Key, Value: *res.Value}, nil
}

func composePlan(kind string) func(context.Context, *Env, json.RawMessage) (any, error) {
	return func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		_, req, err := decodeCompose(raw, kind, composeinfo.ModeReview)
		if err != nil {
			return nil, err
		}
		if err := requireSession(env); err != nil {
			return nil, err
		}
		if env.Writes == nil {
			return nil, &proto.Error{Code: proto.CodeUnavailable, Message: "the operation journal is not available, so nothing can be reviewed"}
		}
		if env.Writes.Locked(composeLock(req)) {
			return nil, &proto.Error{Code: proto.CodeBusy, Message: "another operation on this project is in progress"}
		}
		cctx, cancel := context.WithTimeout(ctx, composePlanBudget[kind])
		defer cancel()
		res, err := env.callCompose(cctx, req)
		if err != nil {
			return nil, &proto.Error{Code: proto.CodeUnavailable, Message: composeHelperDown}
		}
		if res.NotFound {
			return nil, &proto.Error{Code: proto.CodeNotFound, Message: res.Refused}
		}
		if !validProjectResult(res.Project, req) {
			return nil, &proto.Error{Code: proto.CodeInternal, Message: "unexpected helper answer"}
		}
		risk := composeinfo.Risk(kind, req.Action)
		out := composeinfo.PlanView{Project: res.Project, Review: res.Review, Refused: res.Refused, Conflict: res.Conflict, Risk: risk, StepUpRequired: risk != RiskReversible}
		if res.Refused != "" || !composeinfo.ValidHash(res.Digest) {
			if out.Refused == "" {
				out.Refused = "the helper did not return a reviewable plan"
			}
			return out, nil
		}
		tok, b, err := env.Writes.Mint(writes.Binding{Op: composeOpName[kind], Action: req.Action, Target: composeTarget(req),
			Actor: env.Actor.User, Session: env.Actor.Session, StateDigest: res.Digest, Risk: risk})
		if err != nil {
			return nil, &proto.Error{Code: proto.CodeInternal, Message: "could not issue a plan token"}
		}
		exp := b.Expires
		out.Token, out.ExpiresAt = tok, &exp
		return out, nil
	}
}

// Budgets for the helper call, each below the op's broker timeout (pinned by
// TestComposeBudgetsFitOpTimeouts). A review runs at most two config commands
// of 30 s each; an apply runs at most one command: 10 minutes for up, pull and
// recreate, 3 minutes for the others, none for adopt; an edit apply validates
// the candidate again (two 30 s commands).
var (
	composePlanBudget  = map[string]time.Duration{composeinfo.KindLifecycle: 100 * time.Second, composeinfo.KindDestroy: 100 * time.Second, composeinfo.KindAdopt: 60 * time.Second, composeinfo.KindEdit: 100 * time.Second}
	composeApplyBudget = map[string]time.Duration{composeinfo.KindLifecycle: 11 * time.Minute, composeinfo.KindDestroy: 4 * time.Minute, composeinfo.KindAdopt: 60 * time.Second, composeinfo.KindEdit: 100 * time.Second}
)

func composeApply(kind string) func(context.Context, *Env, json.RawMessage) (any, error) {
	return func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		a, req, err := decodeCompose(raw, kind, composeinfo.ModeApply)
		if err != nil {
			return nil, err
		}
		if err := requireSession(env); err != nil {
			return nil, err
		}
		if env.Writes == nil {
			return nil, &proto.Error{Code: proto.CodeUnavailable, Message: "the operation journal is not available, so nothing was run"}
		}
		op := composeOpName[kind]
		b, err := env.Writes.Consume(a.Token, writes.Request{Op: op, Action: req.Action, Target: composeTarget(req),
			Actor: env.Actor.User, Session: env.Actor.Session, StepUpAt: env.Actor.StepUpAt})
		switch {
		case errors.Is(err, writes.ErrStepUp):
			return nil, &proto.Error{Code: proto.CodeStepUpRequired, Message: "re-enter your password to confirm this operation"}
		case err != nil:
			return nil, &proto.Error{Code: proto.CodeInvalidToken, Message: "the plan is invalid, expired or already used; review it again"}
		}
		unlock, err := env.Writes.Lock(composeLock(req))
		if err != nil {
			return nil, &proto.Error{Code: proto.CodeBusy, Message: "another operation on this project is in progress"}
		}
		defer unlock()
		rec := writes.Record{Op: op, Action: req.Action, Target: composeTarget(req), Actor: env.Actor.User,
			RequestID: env.Actor.RequestID, TokenID: b.ID, Risk: b.Risk, State: b.StateDigest}
		opID, err := env.Writes.Intent(rec)
		if err != nil {
			return nil, &proto.Error{Code: proto.CodeUnavailable, Message: "the operation journal cannot be written; nothing was run"}
		}
		rec.OpID = opID
		req.Digest, req.Actor = b.StateDigest, env.Actor.User
		cctx, cancel := context.WithTimeout(context.Background(), composeApplyBudget[kind])
		res, callErr := env.callCompose(cctx, req)
		cancel()
		out := classifyCompose(opID, req, res, callErr)
		rec.Outcome, rec.Message = out.Outcome, out.Message
		if out.Run != nil && len(out.Run.Steps) > 0 {
			code := out.Run.Steps[len(out.Run.Steps)-1].ExitCode
			rec.ExitCode = &code
		}
		if err := env.Writes.Outcome(rec); err != nil {
			out.Message += " Warning: the outcome could not be written to the operation journal."
		}
		return out, nil
	}
}

const composeRecovery = "Look at the project's containers and the command output, fix the cause, then review a new plan. Nothing is retried automatically."

func classifyCompose(opID string, req composeinfo.Request, res composeinfo.Result, callErr error) composeinfo.ApplyView {
	out := composeinfo.ApplyView{OperationID: opID, Run: res.Run}
	switch {
	case callErr != nil:
		out.Outcome = OutcomeUncertain
		out.Message = "The helper did not return a result. The operation may have run. It was not retried."
		out.Recovery = []string{composeRecovery}
		return out
	case res.Refused != "" && (res.Run == nil || len(res.Run.Steps) == 0):
		out.Outcome = OutcomeFailed
		out.Message = "Nothing was changed: " + res.Refused + "."
		return out
	case res.Run == nil:
		out.Outcome = OutcomeUncertain
		out.Message = "The helper returned no result."
		out.Recovery = []string{composeRecovery}
		return out
	}
	if n := len(res.Run.Steps); n > 0 && res.Run.Steps[n-1].ExitCode != 0 {
		out.Outcome = OutcomeFailed
		out.Message = fmt.Sprintf("docker compose %s exited with status %d. It may have changed some containers before it stopped; see the output and the observed state.",
			req.Action, res.Run.Steps[n-1].ExitCode)
		out.Recovery = []string{composeRecovery}
		return out
	}
	out.Outcome = OutcomeSucceeded
	switch req.Kind {
	case composeinfo.KindAdopt:
		out.Message = "The project is adopted. HomeControl recorded its files' hashes."
	case composeinfo.KindEdit:
		out.Message = req.Edit.File + " was saved. Bring the project up to apply the change to running containers."
	case composeinfo.KindDestroy:
		out.Message = "docker compose down --volumes finished."
	default:
		out.Message = "docker compose " + req.Action + " finished."
	}
	return out
}
