// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package ops

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"homelab-control/backend/internal/broker/proto"
	. "homelab-control/backend/internal/broker/types"
	"homelab-control/backend/internal/broker/writes"
	"homelab-control/backend/internal/filesperms"
)

// M12-2 ownership and permission fixes (owner 2026-12-18: "Let HomeControl
// run Chown and Chmod"; ADR 0017 item 8, ADR 0008 Amendment 23, Proposed).
// The broker holds no file-ownership capability. Every op dials the opt-in,
// socket-activated hc-files-perms helper, which re-resolves each {root, path}
// selection against the file manager's roots, refuses protected system paths
// and symlinks, and changes entries through file descriptors.
//
//   - files.permissions.check (files.read): read-only scan report.
//   - files.permissions.plan / .apply (files.write): ADR 0011 pair, risk
//     disruptive (password re-entry), lock files-permissions. The plan binds
//     every target's request and scanned state; apply refuses a target whose
//     selected entry changed since. No rollback: the outcome reports
//     changed, skipped and failed counts.
//   - docker.onboarding.plan / .apply (docker.configure): ADR 0011 pair, risk
//     reversible, lock docker-onboarding. Creates only missing directories
//     with the preset owner and mode and verifies them; existing directories
//     are never changed.

// filesPermsSock is the hc-files-perms helper socket; tests point it elsewhere.
var filesPermsSock = "/run/homelab-control/files-perms.sock"

const (
	filesPermsCheckOp  = "files.permissions.check"
	filesPermsPlanOp   = "files.permissions.plan"
	filesPermsApplyOp  = "files.permissions.apply"
	filesPermsLock     = "files-permissions"
	filesPermsAction   = "permissions"
	filesPermsMaxReply = proto.MaxResponse - 64<<10
	// filesPermsHelperBudget is how long the broker waits for a scan or a
	// walk that changes entries (the walk is bounded by MaxEntries).
	filesPermsHelperBudget = 4 * time.Minute
)

var (
	errFilesPermsDisabled = errors.New("files-perms helper disabled")
	errFilesPermsNoAnswer = errors.New("files-perms helper closed without an answer")
)

// Operator wording for helper states; no helper internals reach the answer.
const (
	FilesPermsHelperAvailable = "available"
	FilesPermsHelperDisabled  = "disabled"
	FilesPermsHelperError     = "error"

	filesPermsDisabledReason = "The ownership helper (hc-files-perms) is not enabled on this host. An administrator enables it with /etc/homelab-control/files-perms.enabled and systemctl enable --now homelab-control-files-perms.socket."
	filesPermsNoAnswerReason = "The ownership helper socket is enabled, but the helper did not start or did not answer. Check that /etc/homelab-control/files-perms.enabled exists, and see journalctl -u 'homelab-control-files-perms@*'."
	filesPermsErrorReason    = "The ownership helper's answer could not be read."
)

func (env *Env) callFilesPerms(ctx context.Context, req filesperms.Request) (filesperms.Result, error) {
	if env.FilesPerms != nil {
		return env.FilesPerms(ctx, req)
	}
	var zero filesperms.Result
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", filesPermsSock)
	if err != nil {
		if isNoSocket(err) {
			return zero, errFilesPermsDisabled
		}
		return zero, err
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	body, _ := json.Marshal(req)
	if _, err := conn.Write(append(body, '\n')); err != nil {
		if closedEarly(err) {
			return zero, errFilesPermsNoAnswer
		}
		return zero, err
	}
	if uc, ok := conn.(*net.UnixConn); ok {
		_ = uc.CloseWrite()
	}
	b, err := io.ReadAll(io.LimitReader(conn, filesPermsMaxReply+1))
	if err != nil {
		if closedEarly(err) && len(bytes.TrimSpace(b)) == 0 {
			return zero, errFilesPermsNoAnswer
		}
		return zero, err
	}
	if len(b) > filesPermsMaxReply {
		return zero, errors.New("files-perms answer too large")
	}
	if len(bytes.TrimSpace(b)) == 0 {
		return zero, errFilesPermsNoAnswer
	}
	var res filesperms.Result
	if err := json.Unmarshal(b, &res); err != nil {
		return zero, err
	}
	if res.Version != filesperms.ProtocolVersion {
		return zero, errors.New("files-perms protocol mismatch")
	}
	return res, nil
}

// askFilesPerms runs one helper call and sorts failures into helper states.
func (env *Env) askFilesPerms(ctx context.Context, req filesperms.Request) (filesperms.Result, string, string, bool) {
	cctx, cancel := context.WithTimeout(ctx, filesPermsHelperBudget)
	defer cancel()
	res, err := env.callFilesPerms(cctx, req)
	switch {
	case errors.Is(err, errFilesPermsDisabled):
		return res, FilesPermsHelperDisabled, filesPermsDisabledReason, false
	case errors.Is(err, errFilesPermsNoAnswer):
		return res, FilesPermsHelperDisabled, filesPermsNoAnswerReason, false
	case err != nil:
		return res, FilesPermsHelperError, filesPermsErrorReason, false
	case res.Error != "":
		return res, FilesPermsHelperError, "The ownership helper refused the request.", false
	}
	return res, FilesPermsHelperAvailable, "", true
}

// FilesPermsCheck is the check (scan) answer.
type FilesPermsCheck struct {
	Helper  string                    `json:"helper"`
	Reason  string                    `json:"reason,omitempty"`
	Targets []filesperms.TargetReport `json:"targets"`
}

// FilesPermsPlan is the review the API shows. Token is empty when a target
// is refused or nothing would change (Ready false).
type FilesPermsPlan struct {
	Helper         string                    `json:"helper"`
	Reason         string                    `json:"reason,omitempty"`
	Ready          bool                      `json:"ready"`
	Risk           string                    `json:"risk"`
	StepUpRequired bool                      `json:"step_up_required"`
	Token          string                    `json:"token,omitempty"`
	ExpiresAt      *time.Time                `json:"expires_at,omitempty"`
	Targets        []filesperms.TargetReport `json:"targets"`
	// Expect is each target's scanned state, in target order; apply sends it back.
	Expect       []string `json:"expect"`
	Consequences []string `json:"consequences"`
}

// FilesPermsOutcome is the apply result.
type FilesPermsOutcome struct {
	OperationID string                    `json:"operation_id"`
	Outcome     string                    `json:"outcome"`
	Message     string                    `json:"message"`
	Targets     []filesperms.TargetReport `json:"targets"`
}

type filesPermsArgs struct {
	Targets []filesperms.Target `json:"targets"`
	// AcknowledgeRootOwner must be "root" when a target sets UID or GID 0.
	AcknowledgeRootOwner string `json:"acknowledge_root_owner,omitempty"`
	Token                string `json:"token,omitempty"`
}

func badPerms(msg string) error { return &proto.Error{Code: proto.CodeBadRequest, Message: msg} }

// decodeFilesPermsArgs validates the closed argument set for one phase:
// "check" and "plan" (no expect, no token) or "apply" (expect and token).
func decodeFilesPermsArgs(raw json.RawMessage, phase string) (filesPermsArgs, error) {
	var a filesPermsArgs
	if err := proto.DecodeArgs(raw, &a); err != nil {
		return a, badPerms("arguments must be {targets, acknowledge_root_owner, token}")
	}
	if len(a.Targets) == 0 || len(a.Targets) > filesperms.MaxTargets {
		return a, badPerms("between 1 and " + strconv.Itoa(filesperms.MaxTargets) + " targets are needed")
	}
	apply := phase == "apply"
	if apply != (a.Token != "") {
		if apply {
			return a, badPerms("the plan token is missing")
		}
		return a, badPerms("a plan or check does not take a token")
	}
	if phase == "check" && a.AcknowledgeRootOwner != "" {
		return a, badPerms("a check does not take an acknowledgement")
	}
	if a.AcknowledgeRootOwner != "" && a.AcknowledgeRootOwner != "root" {
		return a, badPerms(`acknowledge_root_owner must be exactly "root"`)
	}
	rootOwner := false
	for _, t := range a.Targets {
		if err := filesperms.ValidateTarget(t, apply); err != nil {
			return a, badPerms(err.Error())
		}
		if (t.UID != nil && *t.UID == 0) || (t.GID != nil && *t.GID == 0) {
			rootOwner = true
		}
	}
	if rootOwner && phase != "check" && a.AcknowledgeRootOwner != "root" {
		return a, &proto.Error{Code: proto.CodePolicyDenied, Message: `giving files to UID or GID 0 (root) needs the typed acknowledgement "root"`}
	}
	return a, nil
}

// filesPermsAuditArgs records counts and root ids only, never paths or IDs.
func filesPermsAuditArgs(raw json.RawMessage) string {
	var a filesPermsArgs
	if proto.DecodeArgs(raw, &a) != nil || len(a.Targets) == 0 || len(a.Targets) > filesperms.MaxTargets {
		return "invalid args"
	}
	return "targets=" + strconv.Itoa(len(a.Targets)) + " roots=" + rootIDs(a.Targets)
}

func rootIDs(ts []filesperms.Target) string {
	seen := map[string]bool{}
	var ids []string
	for _, t := range ts {
		if filesperms.ValidRootID(t.Root) && !seen[t.Root] {
			seen[t.Root] = true
			ids = append(ids, t.Root)
		}
	}
	sort.Strings(ids)
	return strings.Join(ids, ",")
}

// filesPermsDigest binds the requested change of every target, the scanned
// state of each selected entry and the root-owner acknowledgement.
func filesPermsDigest(ts []filesperms.Target, states []string, ack string) string {
	h := sha256.New()
	for i, t := range ts {
		h.Write([]byte(filesperms.TargetDigest(t)))
		h.Write([]byte{0})
		if i < len(states) {
			h.Write([]byte(states[i]))
		}
		h.Write([]byte{0})
	}
	h.Write([]byte(ack))
	return hex.EncodeToString(h.Sum(nil))
}

func requireWriteActor(env *Env) error {
	if env.Actor.User == "" || env.Actor.Session == "" {
		return &proto.Error{Code: proto.CodeForbidden, Message: "write operations must be requested from an authenticated session"}
	}
	if env.Writes == nil {
		return &proto.Error{Code: proto.CodeUnavailable, Message: "the operation journal is not available, so the change cannot be reviewed"}
	}
	return nil
}

func filesPermsCheck(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
	a, err := decodeFilesPermsArgs(raw, "check")
	if err != nil {
		return nil, err
	}
	res, helper, reason, ok := env.askFilesPerms(ctx, filesperms.Request{Version: filesperms.ProtocolVersion, Action: filesperms.ActionScan, Targets: a.Targets})
	out := FilesPermsCheck{Helper: helper, Reason: reason, Targets: []filesperms.TargetReport{}}
	if !ok {
		return out, nil
	}
	if len(res.Targets) != len(a.Targets) {
		return FilesPermsCheck{Helper: FilesPermsHelperError, Reason: filesPermsErrorReason, Targets: []filesperms.TargetReport{}}, nil
	}
	out.Targets = res.Targets
	return out, nil
}

func filesPermsPlan(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
	a, err := decodeFilesPermsArgs(raw, "plan")
	if err != nil {
		return nil, err
	}
	if err := requireWriteActor(env); err != nil {
		return nil, err
	}
	if env.Writes.Locked(filesPermsLock) {
		return nil, &proto.Error{Code: proto.CodeBusy, Message: "another ownership change is in progress"}
	}
	out := FilesPermsPlan{Risk: RiskDisruptive, StepUpRequired: true, Targets: []filesperms.TargetReport{}, Expect: []string{}, Consequences: filesPermsConsequences()}
	res, helper, reason, ok := env.askFilesPerms(ctx, filesperms.Request{Version: filesperms.ProtocolVersion, Action: filesperms.ActionScan, Targets: a.Targets})
	out.Helper, out.Reason = helper, reason
	if !ok {
		return out, nil
	}
	if len(res.Targets) != len(a.Targets) {
		out.Helper, out.Reason = FilesPermsHelperError, filesPermsErrorReason
		return out, nil
	}
	out.Targets = res.Targets
	changes := 0
	ready := true
	for _, r := range res.Targets {
		out.Expect = append(out.Expect, r.State)
		if r.Refused != "" {
			ready = false
		}
		changes += r.Change
	}
	if !ready || changes == 0 {
		return out, nil
	}
	tok, b, err := env.Writes.Mint(writes.Binding{
		Op: filesPermsApplyOp, Action: filesPermsAction, Target: "roots:" + rootIDs(a.Targets), Actor: env.Actor.User,
		Session: env.Actor.Session, StateDigest: filesPermsDigest(a.Targets, out.Expect, a.AcknowledgeRootOwner), Risk: RiskDisruptive,
	})
	if err != nil {
		return nil, &proto.Error{Code: proto.CodeInternal, Message: "could not issue a plan token"}
	}
	out.Ready, out.Token, out.ExpiresAt = true, tok, &b.Expires
	return out, nil
}

func filesPermsConsequences() []string {
	return []string{
		"Owner, group and mode are changed in place; there is no automatic undo. The plan's scan record keeps the previous owner and mode of each selected entry so a new plan can restore them.",
		"Symbolic links are never followed or changed. Mount points inside a tree are not entered unless the plan says so.",
		"Running containers keep running. Stop an app first if it writes to these folders during the change.",
	}
}

func filesPermsApply(_ context.Context, env *Env, raw json.RawMessage) (any, error) {
	a, err := decodeFilesPermsArgs(raw, "apply")
	if err != nil {
		return nil, err
	}
	if err := requireWriteActor(env); err != nil {
		return nil, err
	}
	states := make([]string, len(a.Targets))
	for i, t := range a.Targets {
		states[i] = t.Expect
	}
	target := "roots:" + rootIDs(a.Targets)
	b, err := env.Writes.Consume(a.Token, writes.Request{
		Op: filesPermsApplyOp, Action: filesPermsAction, Target: target, Actor: env.Actor.User,
		Session: env.Actor.Session, StepUpAt: env.Actor.StepUpAt,
	})
	switch {
	case errors.Is(err, writes.ErrStepUp):
		return nil, &proto.Error{Code: proto.CodeStepUpRequired, Message: "re-enter your password to confirm this ownership change"}
	case err != nil:
		return nil, &proto.Error{Code: proto.CodeInvalidToken, Message: "the plan is invalid, expired or already used; review the change again"}
	}
	if b.StateDigest != filesPermsDigest(a.Targets, states, a.AcknowledgeRootOwner) {
		return nil, &proto.Error{Code: proto.CodeConflict, Message: "the request changed since it was reviewed; nothing was done. Review it again."}
	}
	unlock, err := env.Writes.Lock(filesPermsLock)
	if err != nil {
		return nil, &proto.Error{Code: proto.CodeBusy, Message: "another ownership change is in progress"}
	}
	defer unlock()
	rec := writes.Record{Op: filesPermsApplyOp, Action: filesPermsAction, Target: target, Actor: env.Actor.User,
		RequestID: env.Actor.RequestID, TokenID: b.ID, Risk: b.Risk, State: b.StateDigest}
	opID, err := env.Writes.Intent(rec)
	if err != nil {
		return nil, &proto.Error{Code: proto.CodeUnavailable, Message: "the operation journal cannot be written; nothing was changed"}
	}
	rec.OpID = opID
	// The walk must finish or fail on its own once started; the caller's
	// cancellation does not interrupt it half-way.
	res, helper, _, ok := env.askFilesPerms(context.Background(), filesperms.Request{Version: filesperms.ProtocolVersion, Action: filesperms.ActionApply, Targets: a.Targets})
	out := FilesPermsOutcome{OperationID: opID, Targets: []filesperms.TargetReport{}}
	switch {
	case !ok && helper == FilesPermsHelperDisabled:
		out.Outcome, out.Message = OutcomeFailed, "The ownership helper is not enabled or did not start. Nothing was changed."
	case !ok || len(res.Targets) != len(a.Targets):
		out.Outcome, out.Message = OutcomeUncertain, "The ownership helper did not return a usable result. Run a new check before trying again; it was not retried."
	default:
		out.Targets = res.Targets
		out.Outcome, out.Message = filesPermsSummary(res.Targets)
	}
	rec.Outcome, rec.Message = out.Outcome, out.Message
	if err := env.Writes.Outcome(rec); err != nil {
		out.Message += " The outcome could not be written to the operation journal."
	}
	return out, nil
}

// filesPermsSummary is a fixed sentence with counts only.
func filesPermsSummary(ts []filesperms.TargetReport) (string, string) {
	changed, failed, refused, partial := 0, 0, 0, false
	for _, t := range ts {
		changed += t.Changed
		failed += t.Failed
		if t.Refused != "" {
			refused++
		}
		partial = partial || t.Partial
	}
	msg := "Changed " + strconv.Itoa(changed) + " entries; " + strconv.Itoa(failed) + " failed; " + strconv.Itoa(refused) + " targets refused."
	switch {
	case failed == 0 && refused == 0 && !partial:
		return OutcomeSucceeded, msg
	case changed == 0:
		return OutcomeFailed, msg + " Nothing was changed."
	default:
		return OutcomeFailed, msg + " The change is partial; run a new check to see what is left. There is no automatic undo."
	}
}

func isNoSocket(err error) bool {
	return errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED)
}
