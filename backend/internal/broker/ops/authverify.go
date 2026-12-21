// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package ops

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	if err := dec.Decode(&a); err != nil || a.Password == "" || len(a.Password) > 511 {
		return nil, &proto.Error{Code: proto.CodeBadRequest, Message: "a username and password are required"}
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
	if !authUserLimit.allow(a.Username, start) || !authLimit.allow(start) {
		return AuthVerifyResult{Reason: AuthRefusedLimited}, nil
	}
	run := env.Chkpwd
	if run == nil {
		if env.RootExec == nil {
			return nil, &proto.Error{Code: proto.CodeUnavailable, Message: "password checking is not available"}
		}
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
		return nil, &proto.Error{Code: proto.CodeUnavailable, Message: "the password could not be checked (unix_chkpwd)"}
	}
	if code != 0 {
		return AuthVerifyResult{Reason: AuthRefusedPassword}, nil
	}
	code, err = run(ctx, runner.RootUnixChkpwdExpiry, nil, a.Username)
	if err != nil {
		return nil, &proto.Error{Code: proto.CodeUnavailable, Message: "the account could not be checked (unix_chkpwd)"}
	}
	if code != 0 {
		return AuthVerifyResult{Reason: AuthRefusedExpired}, nil
	}
	return AuthVerifyResult{Accepted: true}, nil
}
