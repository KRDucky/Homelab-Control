// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package ops

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"homelab-control/backend/internal/audit"
	"homelab-control/backend/internal/broker/proto"
	. "homelab-control/backend/internal/broker/types"
	"homelab-control/backend/internal/broker/writes"
	"homelab-control/backend/internal/replaceexec"
	"homelab-control/backend/internal/replaceplan"
)

type fakeReplace struct {
	got     []replaceexec.Request
	refuse  string
	steps   []replaceexec.StepResult
	callErr error
}

func (f *fakeReplace) call(_ context.Context, req replaceexec.Request) (replaceexec.Result, error) {
	f.got = append(f.got, req)
	if f.callErr != nil && req.Mode == replaceexec.ModeApply {
		return replaceexec.Result{}, f.callErr
	}
	res := replaceexec.Result{Version: 1, Report: replaceplan.Report{OK: true}, Digest: "d1",
		Commands: [][]string{{"zpool", "replace", "tank", "vdb", "/dev/disk/by-id/virtio-NEW1"}}}
	if req.Mode == replaceexec.ModeApply {
		res.Refused, res.Steps = f.refuse, f.steps
	}
	return res, nil
}

func newReplaceEnv(t *testing.T, f *fakeReplace) *Env {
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
	return &Env{Writes: fw, ReplaceHelper: f.call,
		Actor: proto.Actor{User: "alice", Session: "s1", RequestID: "r1", StepUpAt: time.Now().Unix()}}
}

var replaceReq = replaceplan.Request{Technology: "zfs", Target: "tank", Member: "vdb", New: "virtio-NEW1"}

func reviewReplace(t *testing.T, env *Env) ReplaceReview {
	t.Helper()
	raw, _ := json.Marshal(replaceReq)
	got, err := replacePlan(context.Background(), env, raw)
	if err != nil {
		t.Fatal(err)
	}
	return got.(ReplaceReview)
}

func applyReplace(t *testing.T, env *Env, token, serial string) (ReplaceOutcome, error) {
	t.Helper()
	raw, _ := json.Marshal(replaceApplyArgs{Request: replaceReq, Token: token, ConfirmSerial: serial})
	got, err := replaceApply(context.Background(), env, raw)
	if err != nil {
		return ReplaceOutcome{}, err
	}
	return got.(ReplaceOutcome), nil
}

func TestReplacePlanBindsTheHelperDigest(t *testing.T) {
	f := &fakeReplace{steps: []replaceexec.StepResult{{Argv: []string{"zpool", "replace"}, ExitCode: 0}}}
	env := newReplaceEnv(t, f)
	rv := reviewReplace(t, env)
	if rv.Token == "" || !rv.StepUpRequired || !rv.ConfirmSerial || rv.Risk != RiskDestructive || len(rv.Commands) != 1 {
		t.Fatalf("%+v", rv)
	}
	out, err := applyReplace(t, env, rv.Token, "NEW1")
	if err != nil || out.Outcome != OutcomeSucceeded {
		t.Fatalf("%+v %v", out, err)
	}
	last := f.got[len(f.got)-1]
	if last.Mode != replaceexec.ModeApply || last.Digest != "d1" || last.ConfirmSerial != "NEW1" || last.Plan != replaceReq {
		t.Fatalf("apply request %+v", last)
	}
	// The token is single use.
	if _, err := applyReplace(t, env, rv.Token, "NEW1"); !isCode(err, proto.CodeInvalidToken) {
		t.Fatalf("reuse: %v", err)
	}
}

func isCode(err error, code string) bool {
	var pe *proto.Error
	return errors.As(err, &pe) && pe.Code == code
}

func TestReplaceRefusedReviewHasNoToken(t *testing.T) {
	f := &fakeReplace{}
	env := newReplaceEnv(t, f)
	env.ReplaceHelper = func(context.Context, replaceexec.Request) (replaceexec.Result, error) {
		return replaceexec.Result{Version: 1, Refused: "the plan's checks do not pass"}, nil
	}
	if rv := reviewReplace(t, env); rv.Token != "" || rv.Refused == "" {
		t.Fatalf("%+v", rv)
	}
}

func TestReplaceApplyNeedsStepUpAndSerial(t *testing.T) {
	env := newReplaceEnv(t, &fakeReplace{})
	rv := reviewReplace(t, env)
	if _, err := applyReplace(t, env, rv.Token, ""); !isCode(err, proto.CodeBadRequest) {
		t.Fatalf("no serial: %v", err)
	}
	env.Actor.StepUpAt = 0
	if _, err := applyReplace(t, env, rv.Token, "NEW1"); !isCode(err, proto.CodeStepUpRequired) {
		t.Fatalf("no step-up: %v", err)
	}
}

func TestReplaceOutcomes(t *testing.T) {
	ok := replaceexec.StepResult{Argv: []string{"mdadm", "/dev/md0", "--add", "x"}, ExitCode: 0}
	bad := replaceexec.StepResult{Argv: []string{"mdadm", "/dev/md0", "--replace", "a", "--with", "b"}, ExitCode: 1}
	for name, c := range map[string]struct {
		f    fakeReplace
		want string
		text string
	}{
		"refused":       {fakeReplace{refuse: "the typed serial is not the new disk's label serial"}, OutcomeFailed, "Nothing was run"},
		"first fails":   {fakeReplace{steps: []replaceexec.StepResult{bad}}, OutcomeUncertain, "0 command(s) before it succeeded"},
		"second fails":  {fakeReplace{steps: []replaceexec.StepResult{ok, bad}}, OutcomeUncertain, "1 command(s) before it succeeded"},
		"helper silent": {fakeReplace{callErr: errors.New("eof")}, OutcomeUncertain, "may have run"},
		"all ran":       {fakeReplace{steps: []replaceexec.StepResult{ok}}, OutcomeSucceeded, "rebuild runs in the background"},
	} {
		f := c.f
		env := newReplaceEnv(t, &f)
		out, err := applyReplace(t, env, reviewReplace(t, env).Token, "NEW1")
		if err != nil || out.Outcome != c.want || !strings.Contains(out.Message, c.text) {
			t.Errorf("%s: %+v %v", name, out, err)
		}
		if c.want != OutcomeSucceeded && c.want != OutcomeFailed && len(out.Recovery) == 0 {
			t.Errorf("%s: no recovery guidance", name)
		}
	}
}

func TestReplaceHelperDownIsUnavailable(t *testing.T) {
	env := newReplaceEnv(t, &fakeReplace{})
	env.ReplaceHelper = nil
	old := replaceSock
	replaceSock = filepath.Join(t.TempDir(), "absent.sock")
	defer func() { replaceSock = old }()
	raw, _ := json.Marshal(replaceReq)
	if _, err := replacePlan(context.Background(), env, raw); !isCode(err, proto.CodeUnavailable) {
		t.Fatalf("%v", err)
	}
}

// Codex review of #232, finding 6: a first command that did not finish
// (exit -1: timed out, killed, or not started) may have changed the pool, so
// the outcome is uncertain, as is one that exited non-zero.
func TestReplaceFirstCommandThatDidNotFinishIsUncertain(t *testing.T) {
	step := func(code int) replaceexec.Result {
		return replaceexec.Result{Steps: []replaceexec.StepResult{{Argv: []string{"zpool", "replace", "tank", "vdb", "/dev/disk/by-id/virtio-NEW"}, ExitCode: code}}}
	}
	if out := classifyReplace("op", step(-1), nil); out.Outcome != OutcomeUncertain || len(out.Recovery) == 0 || !strings.Contains(out.Message, "did not finish") {
		t.Fatalf("unfinished: %+v", out)
	}
	// Codex second pass: a started command that exits non-zero may have
	// changed metadata first; it is uncertain too.
	if out := classifyReplace("op", step(1), nil); out.Outcome != OutcomeUncertain || len(out.Recovery) == 0 || !strings.Contains(out.Message, "exited with status 1") {
		t.Fatalf("exit 1: %+v", out)
	}
}
