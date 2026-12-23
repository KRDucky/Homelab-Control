// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package ops

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"homelab-control/backend/internal/broker/proto"
	"homelab-control/backend/internal/broker/runner"
	. "homelab-control/backend/internal/broker/types"
	"homelab-control/backend/internal/sysaccount"
)

// auth.verify (ADR 0018) checks a system account's password for login and
// for the sudo-password step-up. It applies the administrator rule itself
// (sysaccount.Admin), then runs unix_chkpwd as root with the password on
// stdin, then unix_chkpwd chkexpiry. It answers accepted or refused with a
// reason class for the audit log; it never echoes the password.

// AuthVerifyArgs is the request. Password is the only secret any broker op
// receives; it is never logged, journaled or returned.
type AuthVerifyArgs struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// Reason classes of a refusal (audit only; the person is told
// "invalid username or password").
const (
	AuthRefusedAccount  = "account"  // missing, system, no shell, not an administrator
	AuthRefusedPassword = "password" // wrong password
	AuthRefusedExpired  = "expired"  // locked, expired or must change password
	AuthRefusedLimited  = "rate-limited"
	// AuthRefusedCheck: unix_chkpwd could not run after the account check
	// (the password check, or the lock and expiry check after a correct
	// password). An ordinary refusal: "unavailable" here would tell
	// administrator names apart, or confirm a correct password.
	AuthRefusedCheck = "check-failed"
)

// authMinDuration is the least time every auth.verify answer takes, so an
// unknown or ineligible account is not faster than a wrong password.
var authMinDuration = 600 * time.Millisecond

// authLimit bounds password checks (unix_chkpwd runs) broker-wide and
// authUserLimit per account, independently of hc-api's per-user/IP throttle,
// so a compromised hc-api cannot guess quickly. Both apply after the cheap
// account check: names that are not administrators never use them up, and
// guesses against one administrator do not lock out another.
var (
	authLimit     = &rateWindow{max: 60, window: time.Minute}
	authUserLimit = &userRateWindows{max: 20, window: time.Minute, users: map[string]*rateWindow{}}
)

// userRateWindows is one rateWindow per account name. Only administrator
// names reach it; the map is reset if it ever holds maxUsers names.
type userRateWindows struct {
	mu     sync.Mutex
	max    int
	window time.Duration
	users  map[string]*rateWindow
}

const maxRateUsers = 256

func (u *userRateWindows) allow(user string, now time.Time) bool {
	u.mu.Lock()
	w := u.users[user]
	if w == nil {
		if len(u.users) >= maxRateUsers {
			u.users = map[string]*rateWindow{}
		}
		w = &rateWindow{max: u.max, window: u.window}
		u.users[user] = w
	}
	u.mu.Unlock()
	return w.allow(now)
}

type rateWindow struct {
	mu     sync.Mutex
	max    int
	window time.Duration
	times  []time.Time
}

// refund removes the entry recorded at now, for a call that was refused by
// another limit after this one allowed it.
func (r *rateWindow) refund(now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := len(r.times) - 1; i >= 0; i-- {
		if r.times[i].Equal(now) {
			r.times = append(r.times[:i], r.times[i+1:]...)
			return
		}
	}
}

func (u *userRateWindows) refund(user string, now time.Time) {
	u.mu.Lock()
	w := u.users[user]
	u.mu.Unlock()
	if w != nil {
		w.refund(now)
	}
}

func (r *rateWindow) allow(now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	keep := r.times[:0]
	for _, t := range r.times {
		if now.Sub(t) < r.window {
			keep = append(keep, t)
		}
	}
	r.times = keep
	if len(r.times) >= r.max {
		return false
	}
	r.times = append(r.times, now)
	return true
}

// authVerifyAuditResult records the outcome class in the broker audit, so the
// record hc-api cannot change shows guesses apart from sign-ins.
func authVerifyAuditResult(res any) string {
	r, ok := res.(AuthVerifyResult)
	if !ok {
		return ""
	}
	if r.Accepted {
		return "result=accepted"
	}
	return "result=" + r.Reason
}

func authVerifyAuditArgs(raw json.RawMessage) string {
	var a AuthVerifyArgs
	if json.Unmarshal(raw, &a) != nil || !sysaccount.ValidName(a.Username) {
		return ""
	}
	return "user=" + a.Username
}

func authVerify(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
	start := time.Now()
	defer func() {
		if d := authMinDuration - time.Since(start); d > 0 {
			select {
			case <-time.After(d):
			case <-ctx.Done():
			}
		}
	}()
	var a AuthVerifyArgs
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	// A NUL can never be part of a password unix_chkpwd reads; refusing it
	// here, before the account check and the limits, keeps it from using up
	// a limit or answering differently for administrator names.
	if err := dec.Decode(&a); err != nil || a.Password == "" || len(a.Password) > 511 || strings.IndexByte(a.Password, 0) >= 0 {
		return nil, &proto.Error{Code: proto.CodeBadRequest, Message: "a username and password are required"}
	}
	// Whether passwords can be checked at all is decided before the account
	// check, so "unavailable" is the same answer for every name (fourth
	// review). After the account check, a failed run is a counted refusal.
	if env.Chkpwd == nil {
		if err := env.RootExec.Available(runner.RootUnixChkpwdVerify); err != nil {
			return nil, &proto.Error{Code: proto.CodeUnavailable, Message: "password checking is not available (unix_chkpwd)"}
		}
		if err := env.RootExec.Available(runner.RootUnixChkpwdExpiry); err != nil {
			return nil, &proto.Error{Code: proto.CodeUnavailable, Message: "password checking is not available (unix_chkpwd)"}
		}
	}
	etc := env.EtcDir
	if etc == "" {
		etc = "/etc"
	}
	if _, err := sysaccount.Admin(etc, a.Username); err != nil {
		if errors.Is(err, sysaccount.ErrUnreadable) {
			return nil, &proto.Error{Code: proto.CodeUnavailable, Message: "the account files could not be read"}
		}
		return AuthVerifyResult{Reason: AuthRefusedAccount}, nil
	}
	if !authUserLimit.allow(a.Username, start) {
		return AuthVerifyResult{Reason: AuthRefusedLimited}, nil
	}
	if !authLimit.allow(start) {
		authUserLimit.refund(a.Username, start) // no check was made
		return AuthVerifyResult{Reason: AuthRefusedLimited}, nil
	}
	run := env.Chkpwd
	if run == nil {
		run = func(ctx context.Context, t runner.RootTemplate, password []byte, user string) (int, error) {
			var res runner.Result
			var err error
			if password != nil {
				res, err = env.RootExec.RunPassword(ctx, t, password, user)
			} else {
				res, err = env.RootExec.Run(ctx, t, user)
			}
			return res.ExitCode, err
		}
	}
	pw := []byte(a.Password)
	defer clear(pw)
	code, err := run(ctx, runner.RootUnixChkpwdVerify, pw, a.Username)
	if err != nil {
		// Only administrator names get here: an uncounted "unavailable"
		// would tell them apart. An ordinary refusal instead.
		return AuthVerifyResult{Reason: AuthRefusedCheck}, nil
	}
	if code != 0 {
		return AuthVerifyResult{Reason: AuthRefusedPassword}, nil
	}
	code, err = run(ctx, runner.RootUnixChkpwdExpiry, nil, a.Username)
	if err != nil {
		return AuthVerifyResult{Reason: AuthRefusedCheck}, nil
	}
	if code != 0 {
		return AuthVerifyResult{Reason: AuthRefusedExpired}, nil
	}
	return AuthVerifyResult{Accepted: true}, nil
}
