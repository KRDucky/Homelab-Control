// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package ops

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"homelab-control/backend/internal/audit"
	"homelab-control/backend/internal/broker/proto"
	. "homelab-control/backend/internal/broker/types"
	"homelab-control/backend/internal/broker/writes"
	"homelab-control/backend/internal/composeinfo"
)

// fakeCompose stands in for hc-docker-compose. It returns a fixed digest per
// action so the broker's token binding can be checked.
type fakeCompose struct {
	got     []composeinfo.Request
	refuse  string
	exit    int
	callErr error
}

const fakeDigest = "1111111111111111111111111111111111111111111111111111111111111111"

func (f *fakeCompose) call(_ context.Context, req composeinfo.Request) (composeinfo.Result, error) {
	f.got = append(f.got, req)
	if f.callErr != nil && req.Mode == composeinfo.ModeApply {
		return composeinfo.Result{}, f.callErr
	}
	res := composeinfo.Result{Version: 1, Project: &composeinfo.Project{Endpoint: req.Endpoint, Name: req.Project, Writable: true}}
	switch req.Mode {
	case composeinfo.ModeRead:
		if req.Kind == composeinfo.KindReveal {
			v := "s3cret-value"
			res.Value = &v
		}
	case composeinfo.ModeReview:
		res.Review = &composeinfo.Review{Kind: req.Kind, Action: req.Action, Risk: composeinfo.Risk(req.Kind, req.Action)}
		if f.refuse != "" {
			res.Refused = f.refuse
		} else {
			res.Digest = fakeDigest
		}
	case composeinfo.ModeApply:
		if f.refuse != "" {
			res.Refused = f.refuse
			return res, nil
		}
		res.Run = &composeinfo.Run{Steps: []composeinfo.Step{{Argv: []string{"docker", "compose"}, ExitCode: f.exit}}}
	}
	return res, nil
}

func newComposeEnv(t *testing.T, f *fakeCompose, stepUp bool) *Env {
	t.Helper()
	jp := filepath.Join(t.TempDir(), "operations.jsonl")
	l, err := audit.Open(jp)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	fw, err := writes.New(l, jp)
	if err != nil {
		t.Fatal(err)
	}
	a := proto.Actor{User: "alice", Session: "s1", RequestID: "r1"}
	if stepUp {
		a.StepUpAt = time.Now().Unix()
	}
	return &Env{Writes: fw, ComposeHelper: f.call, Actor: a}
}

func planCompose(t *testing.T, env *Env, kind string, args map[string]any) composeinfo.PlanView {
	t.Helper()
	got, err := composePlan(kind)(context.Background(), env, raw(args))
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	return got.(composeinfo.PlanView)
}

func protoCode(err error) string {
	var pe *proto.Error
	if errors.As(err, &pe) {
		return pe.Code
	}
	return ""
}

func TestComposeLifecyclePlanApply(t *testing.T) {
	f := &fakeCompose{}
	env := newComposeEnv(t, f, false)
	base := map[string]any{"endpoint": "system", "project": "web", "action": "up"}
	pv := planCompose(t, env, composeinfo.KindLifecycle, base)
	if pv.Token == "" || pv.StepUpRequired || pv.Risk != composeinfo.RiskReversible {
		t.Fatalf("plan %+v", pv)
	}
	apply := composeApply(composeinfo.KindLifecycle)
	// The token is bound to the action.
	if _, err := apply(context.Background(), env, raw(map[string]any{"endpoint": "system", "project": "web", "action": "pull", "token": pv.Token})); protoCode(err) != proto.CodeInvalidToken {
		t.Fatalf("token for up used for pull: %v", err)
	}
	pv = planCompose(t, env, composeinfo.KindLifecycle, base)
	got, err := apply(context.Background(), env, raw(map[string]any{"endpoint": "system", "project": "web", "action": "up", "token": pv.Token}))
	if err != nil {
		t.Fatal(err)
	}
	out := got.(composeinfo.ApplyView)
	if out.Outcome != OutcomeSucceeded || out.OperationID == "" {
		t.Fatalf("apply %+v", out)
	}
	last := f.got[len(f.got)-1]
	if last.Digest != fakeDigest || last.Actor != "alice" || last.Mode != composeinfo.ModeApply {
		t.Fatalf("helper request %+v", last)
	}
	// Single use.
	if _, err := apply(context.Background(), env, raw(map[string]any{"endpoint": "system", "project": "web", "action": "up", "token": pv.Token})); protoCode(err) != proto.CodeInvalidToken {
		t.Fatalf("token reused: %v", err)
	}
	// Disruptive actions need a step-up.
	pv = planCompose(t, env, composeinfo.KindLifecycle, map[string]any{"endpoint": "system", "project": "web", "action": "down"})
	if !pv.StepUpRequired || pv.Risk != composeinfo.RiskDisruptive {
		t.Fatalf("down plan %+v", pv)
	}
	if _, err := apply(context.Background(), env, raw(map[string]any{"endpoint": "system", "project": "web", "action": "down", "token": pv.Token})); protoCode(err) != proto.CodeStepUpRequired {
		t.Fatalf("down without step-up: %v", err)
	}
	// A non-zero exit is failed; no answer is uncertain.
	envS := newComposeEnv(t, f, true)
	f.exit = 1
	pv = planCompose(t, envS, composeinfo.KindLifecycle, map[string]any{"endpoint": "system", "project": "web", "action": "restart"})
	got, _ = apply(context.Background(), envS, raw(map[string]any{"endpoint": "system", "project": "web", "action": "restart", "token": pv.Token}))
	if o := got.(composeinfo.ApplyView); o.Outcome != OutcomeFailed {
		t.Fatalf("exit 1: %+v", o)
	}
	f.exit, f.callErr = 0, errors.New("eof")
	pv = planCompose(t, envS, composeinfo.KindLifecycle, map[string]any{"endpoint": "system", "project": "web", "action": "restart"})
	got, _ = apply(context.Background(), envS, raw(map[string]any{"endpoint": "system", "project": "web", "action": "restart", "token": pv.Token}))
	if o := got.(composeinfo.ApplyView); o.Outcome != OutcomeUncertain {
		t.Fatalf("no answer: %+v", o)
	}
}

func TestComposeRefusalsAndArgs(t *testing.T) {
	f := &fakeCompose{refuse: "the project is managed by dockhand; adopt it before HomeControl changes it"}
	env := newComposeEnv(t, f, true)
	pv := planCompose(t, env, composeinfo.KindLifecycle, map[string]any{"endpoint": "system", "project": "media", "action": "restart"})
	if pv.Token != "" || !strings.Contains(pv.Refused, "dockhand") {
		t.Fatalf("refused plan minted a token: %+v", pv)
	}
	for name, c := range map[string]struct {
		kind, mode string
		args       map[string]any
	}{
		"down -v as lifecycle":      {composeinfo.KindLifecycle, composeinfo.ModeReview, map[string]any{"endpoint": "system", "project": "web", "action": "down-volumes"}},
		"volumes flag":              {composeinfo.KindLifecycle, composeinfo.ModeReview, map[string]any{"endpoint": "system", "project": "web", "action": "down", "volumes": true}},
		"destroy with action":       {composeinfo.KindDestroy, composeinfo.ModeReview, map[string]any{"endpoint": "system", "project": "web", "action": "down"}},
		"destroy apply w/o confirm": {composeinfo.KindDestroy, composeinfo.ModeApply, map[string]any{"endpoint": "system", "project": "web", "token": "hcp1.x.y"}},
		"apply without token":       {composeinfo.KindLifecycle, composeinfo.ModeApply, map[string]any{"endpoint": "system", "project": "web", "action": "up"}},
		"review with token":         {composeinfo.KindLifecycle, composeinfo.ModeReview, map[string]any{"endpoint": "system", "project": "web", "action": "up", "token": "x"}},
		"caller digest":             {composeinfo.KindLifecycle, composeinfo.ModeApply, map[string]any{"endpoint": "system", "project": "web", "action": "up", "token": "x", "digest": fakeDigest}},
		"bad project":               {composeinfo.KindLifecycle, composeinfo.ModeReview, map[string]any{"endpoint": "system", "project": "../etc", "action": "up"}},
	} {
		var err error
		if c.mode == composeinfo.ModeReview {
			_, err = composePlan(c.kind)(context.Background(), env, raw(c.args))
		} else {
			_, err = composeApply(c.kind)(context.Background(), env, raw(c.args))
		}
		if protoCode(err) != proto.CodeBadRequest {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Without a session nothing is reviewed.
	noSess := newComposeEnv(t, &fakeCompose{}, true)
	noSess.Actor.Session = ""
	if _, err := composePlan(composeinfo.KindAdopt)(context.Background(), noSess, raw(map[string]any{"endpoint": "system", "project": "web"})); protoCode(err) != proto.CodeForbidden {
		t.Fatalf("no session: %v", err)
	}
}

func TestComposeDestroyAndLock(t *testing.T) {
	f := &fakeCompose{}
	env := newComposeEnv(t, f, true)
	pv := planCompose(t, env, composeinfo.KindDestroy, map[string]any{"endpoint": "system", "project": "web"})
	if pv.Risk != composeinfo.RiskDestructive || !pv.StepUpRequired || pv.Token == "" {
		t.Fatalf("destroy plan %+v", pv)
	}
	unlock, err := env.Writes.Lock("docker-project:system/web")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := composePlan(composeinfo.KindLifecycle)(context.Background(), env, raw(map[string]any{"endpoint": "system", "project": "web", "action": "up"})); protoCode(err) != proto.CodeBusy {
		t.Fatalf("plan while locked: %v", err)
	}
	if _, err := composeApply(composeinfo.KindDestroy)(context.Background(), env, raw(map[string]any{"endpoint": "system", "project": "web", "token": pv.Token, "confirm": "web"})); protoCode(err) != proto.CodeBusy {
		t.Fatalf("apply while locked: %v", err)
	}
	unlock()
	pv = planCompose(t, env, composeinfo.KindDestroy, map[string]any{"endpoint": "system", "project": "web"})
	got, err := composeApply(composeinfo.KindDestroy)(context.Background(), env, raw(map[string]any{"endpoint": "system", "project": "web", "token": pv.Token, "confirm": "web"}))
	if err != nil || got.(composeinfo.ApplyView).Outcome != OutcomeSucceeded {
		t.Fatalf("destroy %v %+v", err, got)
	}
	if last := f.got[len(f.got)-1]; last.Confirm != "web" || last.Action != composeinfo.ActionDownVolumes {
		t.Fatalf("helper request %+v", last)
	}
}

func TestComposeRevealNeedsStepUpAndIsNotJournaled(t *testing.T) {
	f := &fakeCompose{}
	env := newComposeEnv(t, f, false)
	args := raw(map[string]any{"endpoint": "system", "project": "web", "key": "DB_PASSWORD"})
	if _, err := dockerProjectReveal(context.Background(), env, args); protoCode(err) != proto.CodeStepUpRequired {
		t.Fatalf("reveal without step-up: %v", err)
	}
	if len(f.got) != 0 {
		t.Fatal("helper asked without step-up")
	}
	env.Actor.StepUpAt = time.Now().Unix()
	got, err := dockerProjectReveal(context.Background(), env, args)
	if err != nil || got.(composeinfo.RevealView).Value != "s3cret-value" {
		t.Fatalf("reveal %v %+v", err, got)
	}
	if a := composeAuditArgs(args); a != "endpoint=system project=web key=DB_PASSWORD" {
		t.Fatalf("audit args %q", a)
	}
	// Audit args of an edit never carry content or values.
	ea := composeAuditArgs(raw(map[string]any{"endpoint": "system", "project": "web", "edit": map[string]any{"file": ".env", "set": map[string]string{"A": "s3cret-value"}}, "token": "hcp1.secret"}))
	if strings.Contains(ea, "s3cret") || strings.Contains(ea, "hcp1") || ea != "endpoint=system project=web file=.env" {
		t.Fatalf("edit audit args %q", ea)
	}
	// Nothing was journaled by a reveal.
	entries, err := env.Writes.Read()
	if err != nil || len(entries) != 0 {
		t.Fatalf("reveal journaled: %v %+v", err, entries)
	}
}

func TestComposeHelperDownIsUnavailable(t *testing.T) {
	env := newComposeEnv(t, &fakeCompose{}, true)
	env.ComposeHelper = nil
	old := composeSock
	composeSock = filepath.Join(t.TempDir(), "missing.sock")
	defer func() { composeSock = old }()
	if _, err := dockerProjectSource(context.Background(), env, raw(map[string]any{"endpoint": "system", "project": "web"})); protoCode(err) != proto.CodeUnavailable {
		t.Fatalf("helper down: %v", err)
	}
}

// TestComposeBudgetsFitOpTimeouts: the helper call of every plan and apply
// ends before the broker op's own timeout, so the broker always journals an
// outcome and answers before hc-api's client gives up (Graphify review of the
// op table: the apply budget was one 11-minute value for every kind, longer
// than destroy (5 min), adopt (90 s) and edit (2 min)).
func TestComposeBudgetsFitOpTimeouts(t *testing.T) {
	reg := Registry()
	for kind, name := range composeOpName {
		for phase, budget := range map[string]time.Duration{"plan": composePlanBudget[kind], "apply": composeApplyBudget[kind]} {
			op, ok := reg[name+"."+phase]
			if !ok || budget <= 0 || budget >= op.Timeout {
				t.Errorf("%s.%s: helper budget %v, op timeout %v", name, phase, budget, op.Timeout)
			}
		}
	}
}
