// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

// Package authtest is an in-memory auth.Accounts for tests. Production
// accounts are system accounts checked by the broker (ADR 0018); tests give
// each user an explicit scope list so authorization denials stay testable.
package authtest

import (
	"context"
	"crypto/subtle"
	"slices"

	"homelab-control/backend/internal/auth"
)

// User is a test account. Disabled accounts refuse login and lose sessions,
// like an account removed from the sudo group.
type User struct {
	Username string
	Password string
	Scopes   []string
	Disabled bool
}

// Users is the mutable account list; Accounts reads it on every call.
// Refuse, when set, is returned as the refusal reason of every Authenticate
// call (for example auth.ReasonUnavailable, as if the broker were down).
type Users struct {
	Users  []User
	Refuse string
}

// Accounts implements auth.Accounts over a Users list.
type Accounts struct{ f *Users }

// New returns accounts backed by f (changes to f apply immediately).
func New(f *Users) *Accounts { return &Accounts{f: f} }

func (a *Accounts) find(name string) (User, bool) {
	for _, u := range a.f.Users {
		if u.Username == name {
			return u, true
		}
	}
	return User{}, false
}

// Authenticate checks the plain-text test password.
func (a *Accounts) Authenticate(_ context.Context, username, password string) (auth.User, string, bool) {
	if a.f.Refuse != "" {
		return auth.User{}, a.f.Refuse, false
	}
	u, ok := a.find(username)
	if !ok || u.Disabled {
		return auth.User{}, "account", false
	}
	if subtle.ConstantTimeCompare([]byte(u.Password), []byte(password)) != 1 {
		return auth.User{}, "password", false
	}
	return auth.User{Username: u.Username, Scopes: slices.Clone(u.Scopes)}, "", true
}

// Lookup returns the current account for a session re-check.
func (a *Accounts) Lookup(username string) (auth.User, bool) {
	u, ok := a.find(username)
	if !ok || u.Disabled {
		return auth.User{}, false
	}
	return auth.User{Username: u.Username, Scopes: slices.Clone(u.Scopes)}, true
}
