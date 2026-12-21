// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"sync"
	"time"

	"homelab-control/backend/internal/auth"
	"homelab-control/backend/internal/broker/proto"
	"homelab-control/backend/internal/sysaccount"
)

// maxPasswordBytes is the longest password accepted, in bytes: one less than
// unix_chkpwd's MAXPASS (512), which includes the NUL terminator.
const maxPasswordBytes = 511

// accountRecheck is how long a per-request account check is reused.
const accountRecheck = 10 * time.Second

// SystemAccounts is the production auth.Accounts (ADR 0018): passwords are
// checked by the broker's auth.verify (unix_chkpwd as root, plus the
// administrator rule); sessions are re-checked against /etc/passwd and
// /etc/group. An administrator holds every scope.
type SystemAccounts struct {
	broker Broker
	etc    string
	now    func() time.Time

	mu    sync.Mutex
	cache map[string]cachedAccount
}

type cachedAccount struct {
	ok bool
	at time.Time
}

// NewSystemAccounts returns system accounts checked through b. etc is "/etc".
func NewSystemAccounts(b Broker, etc string) *SystemAccounts {
	return &SystemAccounts{broker: b, etc: etc, now: time.Now, cache: map[string]cachedAccount{}}
}

// authVerifyResult mirrors the broker's AuthVerifyResult (hc-api does not
// link broker internals).
type authVerifyResult struct {
	Accepted bool   `json:"accepted"`
	Reason   string `json:"reason,omitempty"`
}

// Authenticate asks the broker. Any broker failure refuses (fail closed);
// the refusal class goes to the audit log only.
func (a *SystemAccounts) Authenticate(ctx context.Context, username, password string) (auth.User, string, bool) {
	if a.broker == nil {
		return auth.User{}, auth.ReasonUnavailable, false
	}
	var res authVerifyResult
	args := map[string]string{"username": username, "password": password}
	if err := a.broker.CallWithArgs(ctx, "auth.verify", args, proto.Actor{User: username}, &res); err != nil {
		return auth.User{}, auth.ReasonUnavailable, false
	}
	if !res.Accepted {
		return auth.User{}, res.Reason, false
	}
	a.remember(username, true)
	return auth.User{Username: username, Scopes: auth.AllScopes()}, "", true
}

// Lookup re-checks the administrator rule, reusing an answer for up to
// accountRecheck so a request does not re-read /etc/group each time.
func (a *SystemAccounts) Lookup(username string) (auth.User, bool) {
	now := a.now()
	a.mu.Lock()
	c, hit := a.cache[username]
	a.mu.Unlock()
	if !hit || now.Sub(c.at) >= accountRecheck {
		_, err := sysaccount.Admin(a.etc, username)
		c = a.remember(username, err == nil)
	}
	if !c.ok {
		return auth.User{}, false
	}
	return auth.User{Username: username, Scopes: auth.AllScopes()}, true
}

func (a *SystemAccounts) remember(username string, ok bool) cachedAccount {
	c := cachedAccount{ok: ok, at: a.now()}
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.cache) > 1024 {
		clear(a.cache)
	}
	a.cache[username] = c
	return c
}
