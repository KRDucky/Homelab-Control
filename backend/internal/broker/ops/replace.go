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
	"homelab-control/backend/internal/replaceexec"
	"homelab-control/backend/internal/replaceplan"
)

// M9-2 guided drive replacement (ADR 0008 Amendment 21, ADR 0011). The broker
// holds no device access: hc-storage-replace re-plans from fresh evidence on
// both calls and runs only the reviewed commands. The broker binds the review
// to a plan token, checks step-up, takes the per-target lock and journals the
// outcome.

const (
	replaceOpName = "storage.replace"
	replaceAction = "replace"
)

// replaceSock is the helper socket; tests point it elsewhere.
var replaceSock = "/run/homelab-control/storage-replace.sock"

type replaceApplyArgs struct {
	replaceplan.Request
	Token         string `json:"token"`
	ConfirmSerial string `json:"confirm_serial"`
}

func replaceAuditArgs(raw json.RawMessage) string {
	var a replaceApplyArgs
	if proto.DecodeArgs(raw, &a) != nil {
		return "invalid args"
	}
	return "technology=" + a.Technology
}

func replaceTarget(r replaceplan.Request) string {
	return r.Technology + ":" + r.Target
}

func replaceLock(r replaceplan.Request) string { return "storage-replace:" + replaceTarget(r) }

func validReplaceRequest(r replaceplan.Request) error {
	switch r.Technology {
	case replaceplan.TechZFS, replaceplan.TechMD, replaceplan.TechBtrfs:
	default:
		return &proto.Error{Code: proto.CodeBadRequest, Message: "technology must be zfs, md or btrfs"}
	}
	for _, v := range []string{r.Target, r.Member, r.New} {
		if v == "" || len(v) > 4096 || strings.ContainsAny(v, "\x00\n") {
			return &proto.Error{Code: proto.CodeBadRequest, Message: "target, member and new are required"}
		}
	}
	return nil
}

func (env *Env) callReplace(ctx context.Context, req replaceexec.Request) (replaceexec.Result, error) {
	if env.ReplaceHelper != nil {
		return env.ReplaceHelper(ctx, req)
	}
	var zero replaceexec.Result
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", replaceSock)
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
	b, err := io.ReadAll(io.LimitReader(conn, 1<<20))
	if err != nil {
		return zero, err
	}
	var res replaceexec.Result
	if err := json.Unmarshal(b, &res); err != nil {
		return zero, err
	}
	if res.Version != replaceexec.ProtocolVersion {
		return zero, errors.New("helper protocol")
	}
	return res, nil
}

const replaceHelperDown = "the drive replacement helper (homelab-control-storage-replace.socket) is not enabled or did not answer"

func replacePlan(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
	var req replaceplan.Request
	if err := proto.DecodeArgs(raw, &req); err != nil {
		return nil, &proto.Error{Code: proto.CodeBadRequest, Message: "arguments must be technology, target, member and new"}
	}
	if err := validReplaceRequest(req); err != nil {
		return nil, err
	}
	if env.Actor.User == "" || env.Actor.Session == "" {
		return nil, &proto.Error{Code: proto.CodeForbidden, Message: "write operations must be requested from an authenticated session"}
	}
	if env.Writes == nil {
		return nil, &proto.Error{Code: proto.CodeUnavailable, Message: "the operation journal is not available, so the replacement cannot be reviewed"}
	}
	if env.Writes.Locked(replaceLock(req)) {
		return nil, &proto.Error{Code: proto.CodeBusy, Message: "a replacement on this pool or array is in progress"}
	}
	res, err := env.callReplace(ctx, replaceexec.Request{Version: replaceexec.ProtocolVersion, Mode: replaceexec.ModeReview, Plan: req})
	if err != nil {
		return nil, &proto.Error{Code: proto.CodeUnavailable, Message: replaceHelperDown}
	}
	out := ReplaceReview{Report: res.Report, Commands: res.Commands, Refused: res.Refused, Risk: RiskDestructive,
		StepUpRequired: true, ConfirmSerial: true,
		Consequences: []string{
			"The new disk is overwritten. Its current contents cannot be recovered.",
			"The rebuild runs in the background after the commands return; follow it on the pool or array page.",
			"There is no undo. The checks run again immediately before anything runs.",
		}}
	if res.Refused != "" || res.Digest == "" {
		return out, nil
	}
	tok, b, err := env.Writes.Mint(writes.Binding{Op: replaceOpName, Action: replaceAction, Target: replaceTarget(req),
		Actor: env.Actor.User, Session: env.Actor.Session, StateDigest: res.Digest, Risk: RiskDestructive})
	if err != nil {
		return nil, &proto.Error{Code: proto.CodeInternal, Message: "could not issue a plan token"}
	}
	out.Token, out.ExpiresAt = tok, b.Expires
	return out, nil
}

func replaceApply(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
	var a replaceApplyArgs
	if err := proto.DecodeArgs(raw, &a); err != nil {
		return nil, &proto.Error{Code: proto.CodeBadRequest, Message: "arguments must be the reviewed request, token and confirm_serial"}
	}
	if err := validReplaceRequest(a.Request); err != nil {
		return nil, err
	}
	if a.Token == "" || a.ConfirmSerial == "" {
		return nil, &proto.Error{Code: proto.CodeBadRequest, Message: "the plan token and the typed serial are required"}
	}
	if env.Actor.User == "" || env.Actor.Session == "" {
		return nil, &proto.Error{Code: proto.CodeForbidden, Message: "write operations must be requested from an authenticated session"}
	}
	if env.Writes == nil {
		return nil, &proto.Error{Code: proto.CodeUnavailable, Message: "the operation journal is not available, so nothing was run"}
	}
	b, err := env.Writes.Consume(a.Token, writes.Request{Op: replaceOpName, Action: replaceAction, Target: replaceTarget(a.Request),
		Actor: env.Actor.User, Session: env.Actor.Session, StepUpAt: env.Actor.StepUpAt})
	switch {
	case errors.Is(err, writes.ErrStepUp):
		return nil, &proto.Error{Code: proto.CodeStepUpRequired, Message: "re-enter your password to confirm this replacement"}
	case err != nil:
		return nil, &proto.Error{Code: proto.CodeInvalidToken, Message: "the plan is invalid, expired or already used; review the replacement again"}
	}
	unlock, err := env.Writes.Lock(replaceLock(a.Request))
	if err != nil {
		return nil, &proto.Error{Code: proto.CodeBusy, Message: "a replacement on this pool or array is in progress"}
	}
	defer unlock()
	rec := writes.Record{Op: replaceOpName, Action: replaceAction, Target: replaceTarget(a.Request), Actor: env.Actor.User,
		RequestID: env.Actor.RequestID, TokenID: b.ID, Risk: b.Risk, State: b.StateDigest}
	opID, err := env.Writes.Intent(rec)
	if err != nil {
		return nil, &proto.Error{Code: proto.CodeUnavailable, Message: "the operation journal cannot be written; nothing was run"}
	}
	rec.OpID = opID
	cctx, cancel := context.WithTimeout(context.Background(), replaceApplyBudget)
	res, callErr := env.callReplace(cctx, replaceexec.Request{Version: replaceexec.ProtocolVersion, Mode: replaceexec.ModeApply,
		Plan: a.Request, Digest: b.StateDigest, ConfirmSerial: a.ConfirmSerial})
	cancel()
	out := classifyReplace(opID, res, callErr)
	rec.Outcome, rec.Message = out.Outcome, out.Message
	if n := len(out.Steps); n > 0 {
		code := out.Steps[n-1].ExitCode
		rec.ExitCode = &code
	}
	if err := env.Writes.Outcome(rec); err != nil {
		out.Message += " Warning: the outcome could not be written to the operation journal."
	}
	return out, nil
}

// replaceApplyBudget covers the helper's fresh probes and up to three
// commands of commandTimeout each.
var replaceApplyBudget = 7 * time.Minute

const replaceRecovery = "Do not repeat a command by hand. Check the pool or array status, then review a new plan."

func classifyReplace(opID string, res replaceexec.Result, callErr error) ReplaceOutcome {
	out := ReplaceOutcome{OperationID: opID, Steps: res.Steps}
	if out.Steps == nil {
		out.Steps = []replaceexec.StepResult{}
	}
	ran := len(res.Steps)
	failed := ran > 0 && res.Steps[ran-1].ExitCode != 0
	switch {
	case callErr != nil:
		out.Outcome = OutcomeUncertain
		out.Message = "The helper did not return a result. Commands may have run. It was not retried."
	case res.Refused != "" && ran == 0:
		out.Outcome = OutcomeFailed
		out.Message = "Nothing was run: " + res.Refused + "."
		return out
	case res.Refused != "":
		out.Outcome = OutcomeUncertain
		out.Message = fmt.Sprintf("%d command(s) ran, then the helper refused the rest: %s.", ran, res.Refused)
	case failed && ran == 1 && res.Steps[0].ExitCode < 0:
		// -1: the command timed out, was killed or could not be started; it
		// may have changed the pool or array before it stopped.
		out.Outcome = OutcomeUncertain
		out.Message = fmt.Sprintf("%s did not finish. It may have changed the pool or array. It was not retried.", strings.Join(res.Steps[0].Argv[:2], " "))
	case failed && ran == 1:
		out.Outcome = OutcomeFailed
		out.Message = fmt.Sprintf("%s exited with status %d; nothing else was run.", strings.Join(res.Steps[0].Argv[:2], " "), res.Steps[0].ExitCode)
	case failed:
		out.Outcome = OutcomeUncertain
		last := res.Steps[ran-1]
		out.Message = fmt.Sprintf("%d of the commands ran; %s exited with status %d and the rest were not run.", ran-1, strings.Join(last.Argv[:2], " "), last.ExitCode)
	default:
		out.Outcome = OutcomeSucceeded
		out.Message = "The replacement started. The rebuild runs in the background; follow it on the pool or array page."
		return out
	}
	out.Recovery = []string{replaceRecovery}
	return out
}
