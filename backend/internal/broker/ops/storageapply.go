// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package ops

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"time"

	"homelab-control/backend/internal/broker/proto"
	. "homelab-control/backend/internal/broker/types"
	"homelab-control/backend/internal/broker/writes"
	"homelab-control/backend/internal/storageapply"
)

// Storage writes run in hc-storage-apply (ADR 0019). The broker holds no
// device access: it validates the request, binds the helper's review digest
// to a plan token, checks step-up, takes the identity lock and journals. The
// helper re-reads the disk on review, again immediately before the command,
// and after it; it runs one storage write at a time on the host.

// storageApplySock is the helper socket; tests set Env.StorageApply instead.
var storageApplySock = "/run/homelab-control/storage-apply.sock"

const storageApplyDown = "the storage write helper (homelab-control-storage-apply.socket) is not enabled or did not answer; nothing was written"

// storageApplyLock is shared by every storage write of one persist identity.
// Identity aliases of one disk (a WWN and a serial) are serialized by the
// helper's host-wide write lock.
func storageApplyLock(target string) string { return "storage-apply:" + target }

func (env *Env) callStorageApply(ctx context.Context, req storageapply.Request) (storageapply.Result, error) {
	req.Version = storageapply.ProtocolVersion
	if env.StorageApply != nil {
		return env.StorageApply(ctx, req)
	}
	var zero storageapply.Result
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", storageApplySock)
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
	var res storageapply.Result
	if err := json.Unmarshal(b, &res); err != nil {
		return zero, err
	}
	if res.Version != storageapply.ProtocolVersion {
		return zero, errors.New("helper protocol")
	}
	return res, nil
}

// helperRefusal maps a refused review to a broker error.
func helperRefusal(res storageapply.Result, verb string) error {
	code := proto.CodeUnavailable
	switch res.Code {
	case storageapply.CodeBadRequest:
		code = proto.CodeBadRequest
	case storageapply.CodePolicy:
		code = proto.CodePolicyDenied
	case storageapply.CodeConflict:
		code = proto.CodeConflict
	}
	return &proto.Error{Code: code, Message: res.Refused + "; nothing was " + verb}
}

// storageWrite describes one broker op pair that runs a helper kind.
type storageWrite struct {
	op, action, kind string
	verb             string // past participle: "partitioned", "formatted"
	recovery         []string
	budget           time.Duration // the helper apply call
	risk             string        // empty: destructive
}

func (w storageWrite) riskLevel() string {
	if w.risk == "" {
		return RiskDestructive
	}
	return w.risk
}

// review asks the helper to review req and returns the result or a broker
// error. Nothing is written.
func (w storageWrite) review(ctx context.Context, env *Env, req storageapply.Request) (storageapply.Result, error) {
	req.Mode, req.Kind, req.Digest = storageapply.ModeReview, w.kind, ""
	rctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	res, err := env.callStorageApply(rctx, req)
	if err != nil {
		return res, &proto.Error{Code: proto.CodeUnavailable, Message: storageApplyDown}
	}
	if res.Refused != "" || res.Digest == "" {
		return res, helperRefusal(res, w.verb)
	}
	return res, nil
}

// plan reviews and mints a plan token bound to the helper's digest.
func (w storageWrite) plan(ctx context.Context, env *Env, req storageapply.Request, target string) (storageapply.Result, string, writes.Binding, error) {
	if env.Actor.User == "" || env.Actor.Session == "" {
		return storageapply.Result{}, "", writes.Binding{}, &proto.Error{Code: proto.CodeForbidden, Message: "write operations must be requested from an authenticated session"}
	}
	if env.Writes == nil {
		return storageapply.Result{}, "", writes.Binding{}, &proto.Error{Code: proto.CodeUnavailable, Message: "the broker operation journal is not available, so write operations are disabled"}
	}
	if env.Writes.Locked(storageApplyLock(target)) {
		return storageapply.Result{}, "", writes.Binding{}, &proto.Error{Code: proto.CodeBusy, Message: "another write to this disk is in progress"}
	}
	res, err := w.review(ctx, env, req)
	if err != nil {
		return res, "", writes.Binding{}, err
	}
	tok, b, err := env.Writes.Mint(writes.Binding{Op: w.op, Action: w.action, Target: target,
		Actor: env.Actor.User, Session: env.Actor.Session, StateDigest: res.Digest, Risk: w.riskLevel()})
	if err != nil {
		return res, "", writes.Binding{}, &proto.Error{Code: proto.CodeInternal, Message: "could not issue a plan token"}
	}
	return res, tok, b, nil
}

// refusedRecovery is the recovery of an apply the helper refused before exec.
const refusedRecovery = "Nothing ran, so nothing was changed. Deal with what the message names, then review a new plan."

// applyOutcome is what the apply ops return.
type applyOutcome struct {
	OperationID, Outcome, Message string
	Recovery                      []string
	StartedAt, FinishedAt         time.Time
}

// apply consumes the token, takes the identity lock, checks that a fresh
// review still has the planned digest (a change is a conflict and nothing is
// journaled), writes the intent, has the helper review once more and run,
// and journals the outcome. The command is never retried.
func (w storageWrite) apply(ctx context.Context, env *Env, req storageapply.Request, target, token string) (applyOutcome, error) {
	if env.Writes == nil {
		return applyOutcome{}, &proto.Error{Code: proto.CodeUnavailable, Message: "the broker operation journal is not available, so write operations are disabled"}
	}
	b, err := env.Writes.Consume(token, writes.Request{Op: w.op, Action: w.action, Target: target,
		Actor: env.Actor.User, Session: env.Actor.Session, StepUpAt: env.Actor.StepUpAt})
	switch {
	case errors.Is(err, writes.ErrStepUp):
		return applyOutcome{}, &proto.Error{Code: proto.CodeStepUpRequired, Message: "re-enter your password to confirm this write"}
	case err != nil:
		return applyOutcome{}, &proto.Error{Code: proto.CodeInvalidToken, Message: "the plan is invalid, expired or already used; review it again"}
	}
	unlock, err := env.Writes.Lock(storageApplyLock(target))
	if err != nil {
		return applyOutcome{}, &proto.Error{Code: proto.CodeBusy, Message: "another write to this disk is in progress"}
	}
	defer unlock()
	res, err := w.review(ctx, env, req)
	if err != nil {
		return applyOutcome{}, err
	}
	if res.Digest != b.StateDigest {
		return applyOutcome{}, &proto.Error{Code: proto.CodeConflict, Message: "the disk or the layout changed since it was reviewed; nothing was " + w.verb + ". Review it again."}
	}
	rec := writes.Record{Op: w.op, Action: w.action, Target: target, Actor: env.Actor.User,
		RequestID: env.Actor.RequestID, TokenID: b.ID, Risk: b.Risk, State: b.StateDigest}
	opID, err := env.Writes.Intent(rec)
	if err != nil {
		return applyOutcome{}, &proto.Error{Code: proto.CodeUnavailable, Message: "the operation journal cannot be written; nothing was " + w.verb}
	}
	rec.OpID = opID
	started := time.Now().UTC()
	req.Mode, req.Kind, req.Digest = storageapply.ModeApply, w.kind, b.StateDigest
	actx, cancel := context.WithTimeout(context.Background(), w.budget)
	out, callErr := env.callStorageApply(actx, req)
	cancel()
	o := applyOutcome{OperationID: opID, StartedAt: started, FinishedAt: time.Now().UTC()}
	switch {
	case callErr != nil:
		o.Outcome = OutcomeUncertain
		o.Message = "The storage write helper did not return a result. The command may have run. It was not retried."
	case out.Refused != "":
		// The helper refused before running anything (for example the C-3-1
		// pin found another opener): the generic recovery would wrongly say
		// the disk may be partly changed.
		o.Outcome = OutcomeFailed
		o.Message = "Nothing was " + w.verb + ": " + out.Refused + "."
		o.Recovery = []string{refusedRecovery}
	default:
		o.Outcome, o.Message = out.Outcome, out.Message
		rec.ExitCode = out.ExitCode
		if out.StartedAt != nil && out.FinishedAt != nil {
			o.StartedAt, o.FinishedAt = *out.StartedAt, *out.FinishedAt
		}
	}
	if o.Outcome != OutcomeSucceeded && o.Outcome != OutcomeFailed {
		o.Outcome = OutcomeUncertain
	}
	if o.Outcome != OutcomeSucceeded && o.Recovery == nil {
		o.Recovery = w.recovery
	}
	rec.Outcome, rec.Message = o.Outcome, o.Message
	if err := env.Writes.Outcome(rec); err != nil {
		o.Message += " Warning: the outcome could not be written to the operation journal."
	}
	return o, nil
}
