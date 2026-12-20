// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package ops

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"time"

	"homelab-control/backend/internal/broker/proto"
	. "homelab-control/backend/internal/broker/types"
	"homelab-control/backend/internal/broker/writes"
	"homelab-control/backend/internal/filesperms"
)

// docker.onboarding.plan / .apply (M12-2, ADR 0017 item 8): create the
// directories of the onboarding presets (stacksRoot, appdataRoot, dataRoot
// with its standard tree, extra roots) with the identity preset's owner and
// mode. hc-api validates the presets and sends the directory list and a
// digest of the presets; the presets themselves are saved by hc-api only
// after a successful apply. Existing directories are never changed and
// symlinks are never followed (hc-files-perms dirscan/mkdir).

const (
	dockerOnboardingPlanOp  = "docker.onboarding.plan"
	dockerOnboardingApplyOp = "docker.onboarding.apply"
	dockerOnboardingLock    = "docker-onboarding"
)

var presetsDigestRE = regexp.MustCompile(`^[0-9a-f]{64}$`)

type dockerOnboardingArgs struct {
	Dirs    []filesperms.DirSpec `json:"dirs"`
	Presets string               `json:"presets"`
	Token   string               `json:"token,omitempty"`
}

// DockerOnboardingPlan is the review: every directory with its current state.
type DockerOnboardingPlan struct {
	Helper         string                 `json:"helper"`
	Reason         string                 `json:"reason,omitempty"`
	Ready          bool                   `json:"ready"`
	Risk           string                 `json:"risk"`
	StepUpRequired bool                   `json:"step_up_required"`
	Token          string                 `json:"token,omitempty"`
	ExpiresAt      *time.Time             `json:"expires_at,omitempty"`
	Dirs           []filesperms.DirReport `json:"dirs"`
}

// DockerOnboardingOutcome is the apply result with each directory verified.
type DockerOnboardingOutcome struct {
	OperationID string                 `json:"operation_id"`
	Outcome     string                 `json:"outcome"`
	Message     string                 `json:"message"`
	Dirs        []filesperms.DirReport `json:"dirs"`
}

func decodeOnboardingArgs(raw json.RawMessage, apply bool) (dockerOnboardingArgs, error) {
	var a dockerOnboardingArgs
	if err := proto.DecodeArgs(raw, &a); err != nil {
		return a, badPerms("arguments must be {dirs, presets, token}")
	}
	if len(a.Dirs) == 0 || len(a.Dirs) > filesperms.MaxDirs {
		return a, badPerms("between 1 and " + strconv.Itoa(filesperms.MaxDirs) + " directories are needed")
	}
	if !presetsDigestRE.MatchString(a.Presets) {
		return a, badPerms("presets must be the SHA-256 digest of the reviewed presets")
	}
	if apply != (a.Token != "") {
		if apply {
			return a, badPerms("the plan token is missing")
		}
		return a, badPerms("a plan does not take a token")
	}
	for _, d := range a.Dirs {
		if err := filesperms.ValidateDir(d); err != nil {
			return a, badPerms(err.Error())
		}
	}
	return a, nil
}

func dockerOnboardingAuditArgs(raw json.RawMessage) string {
	var a dockerOnboardingArgs
	if proto.DecodeArgs(raw, &a) != nil || len(a.Dirs) == 0 || len(a.Dirs) > filesperms.MaxDirs {
		return "invalid args"
	}
	ts := make([]filesperms.Target, len(a.Dirs))
	for i, d := range a.Dirs {
		ts[i].Root = d.Root
	}
	return "dirs=" + strconv.Itoa(len(a.Dirs)) + " roots=" + rootIDs(ts)
}

// onboardingDigest binds the requested directories, the presets digest and
// what the scan saw for each directory.
func onboardingDigest(a dockerOnboardingArgs, scan []filesperms.DirReport) string {
	h := sha256.New()
	b, _ := json.Marshal(a.Dirs)
	h.Write(b)
	h.Write([]byte(a.Presets))
	for _, d := range scan {
		h.Write([]byte(d.Refused + "|" + strconv.FormatBool(d.Exists) + "|" + strconv.Itoa(d.Missing) + "|" + d.Owner + "|" + d.Mode + "|" + d.Device + "\x00"))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func onboardingTarget(a dockerOnboardingArgs) string {
	ts := make([]filesperms.Target, len(a.Dirs))
	for i, d := range a.Dirs {
		ts[i].Root = d.Root
	}
	return "roots:" + rootIDs(ts)
}

func (env *Env) onboardingScan(ctx context.Context, a dockerOnboardingArgs) ([]filesperms.DirReport, string, string, bool) {
	res, helper, reason, ok := env.askFilesPerms(ctx, filesperms.Request{Version: filesperms.ProtocolVersion, Action: filesperms.ActionDirScan, Dirs: a.Dirs})
	if ok && len(res.Dirs) != len(a.Dirs) {
		return nil, FilesPermsHelperError, filesPermsErrorReason, false
	}
	return res.Dirs, helper, reason, ok
}

func dockerOnboardingPlan(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
	a, err := decodeOnboardingArgs(raw, false)
	if err != nil {
		return nil, err
	}
	if err := requireWriteActor(env); err != nil {
		return nil, err
	}
	if env.Writes.Locked(dockerOnboardingLock) {
		return nil, &proto.Error{Code: proto.CodeBusy, Message: "Docker onboarding is already being applied"}
	}
	out := DockerOnboardingPlan{Risk: RiskReversible, Dirs: []filesperms.DirReport{}}
	scan, helper, reason, ok := env.onboardingScan(ctx, a)
	out.Helper, out.Reason = helper, reason
	if !ok {
		return out, nil
	}
	out.Dirs = scan
	for _, d := range scan {
		if d.Refused != "" {
			return out, nil
		}
	}
	tok, b, err := env.Writes.Mint(writes.Binding{
		Op: dockerOnboardingApplyOp, Action: "onboard", Target: onboardingTarget(a), Actor: env.Actor.User,
		Session: env.Actor.Session, StateDigest: onboardingDigest(a, scan), Risk: RiskReversible,
	})
	if err != nil {
		return nil, &proto.Error{Code: proto.CodeInternal, Message: "could not issue a plan token"}
	}
	out.Ready, out.Token, out.ExpiresAt = true, tok, &b.Expires
	return out, nil
}

func dockerOnboardingApply(_ context.Context, env *Env, raw json.RawMessage) (any, error) {
	a, err := decodeOnboardingArgs(raw, true)
	if err != nil {
		return nil, err
	}
	if err := requireWriteActor(env); err != nil {
		return nil, err
	}
	target := onboardingTarget(a)
	b, err := env.Writes.Consume(a.Token, writes.Request{
		Op: dockerOnboardingApplyOp, Action: "onboard", Target: target, Actor: env.Actor.User,
		Session: env.Actor.Session, StepUpAt: env.Actor.StepUpAt,
	})
	switch {
	case errors.Is(err, writes.ErrStepUp):
		return nil, &proto.Error{Code: proto.CodeStepUpRequired, Message: "re-enter your password to confirm Docker onboarding"}
	case err != nil:
		return nil, &proto.Error{Code: proto.CodeInvalidToken, Message: "the plan is invalid, expired or already used; review onboarding again"}
	}
	unlock, err := env.Writes.Lock(dockerOnboardingLock)
	if err != nil {
		return nil, &proto.Error{Code: proto.CodeBusy, Message: "Docker onboarding is already being applied"}
	}
	defer unlock()
	ctx := context.Background()
	// Revalidate: the directories must look exactly as they did in the plan.
	scan, _, _, ok := env.onboardingScan(ctx, a)
	if !ok {
		return nil, &proto.Error{Code: proto.CodeUnavailable, Message: "the ownership helper did not answer; nothing was changed"}
	}
	if b.StateDigest != onboardingDigest(a, scan) {
		return nil, &proto.Error{Code: proto.CodeConflict, Message: "the directories or presets changed since they were reviewed; nothing was done. Review onboarding again."}
	}
	rec := writes.Record{Op: dockerOnboardingApplyOp, Action: "onboard", Target: target, Actor: env.Actor.User,
		RequestID: env.Actor.RequestID, TokenID: b.ID, Risk: b.Risk, State: b.StateDigest}
	opID, err := env.Writes.Intent(rec)
	if err != nil {
		return nil, &proto.Error{Code: proto.CodeUnavailable, Message: "the operation journal cannot be written; nothing was changed"}
	}
	rec.OpID = opID
	res, helper, _, ok := env.askFilesPerms(ctx, filesperms.Request{Version: filesperms.ProtocolVersion, Action: filesperms.ActionMkdir, Dirs: a.Dirs})
	out := DockerOnboardingOutcome{OperationID: opID, Dirs: []filesperms.DirReport{}}
	switch {
	case !ok && helper == FilesPermsHelperDisabled:
		out.Outcome, out.Message = OutcomeFailed, "The ownership helper is not enabled or did not start. No directory was created."
	case !ok || len(res.Dirs) != len(a.Dirs):
		out.Outcome, out.Message = OutcomeUncertain, "The ownership helper did not return a usable result. Review onboarding again to see which directories exist."
	default:
		out.Dirs = res.Dirs
		created, failed := 0, 0
		for _, d := range res.Dirs {
			created += d.Created
			if d.Failed || d.Refused != "" || !d.Exists {
				failed++
			}
		}
		out.Message = "Created " + strconv.Itoa(created) + " directories; " + strconv.Itoa(failed) + " failed. Existing directories were not changed."
		out.Outcome = OutcomeSucceeded
		if failed > 0 {
			out.Outcome = OutcomeFailed
		}
	}
	rec.Outcome, rec.Message = out.Outcome, out.Message
	if err := env.Writes.Outcome(rec); err != nil {
		out.Message += " The outcome could not be written to the operation journal."
	}
	return out, nil
}
