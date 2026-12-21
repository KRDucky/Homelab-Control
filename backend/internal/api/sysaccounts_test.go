// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"homelab-control/backend/internal/auth"
	"homelab-control/backend/internal/broker/proto"
)

// verifyBroker answers auth.verify and records what it was sent.
type verifyBroker struct {
	result authVerifyResult
	err    error
	op     string
	args   map[string]string
	actor  proto.Actor
}

func (b *verifyBroker) Call(context.Context, string, proto.Actor, any) error {
	return errors.New("unexpected call")
}

func (b *verifyBroker) CallWithArgs(_ context.Context, op string, args any, actor proto.Actor, out any) error {
	b.op, b.actor = op, actor
	b.args, _ = args.(map[string]string)
	if b.err != nil {
		return b.err
	}
	raw, _ := json.Marshal(b.result)
	return json.Unmarshal(raw, out)
}

func writeEtc(t *testing.T, group string) string {
	t.Helper()
	etc := t.TempDir()
	passwd := "root:x:0:0:root:/root:/bin/bash\nalice:x:1000:1000::/home/alice:/bin/bash\n"
	if err := os.WriteFile(filepath.Join(etc, "passwd"), []byte(passwd), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(etc, "group"), []byte(group), 0o644); err != nil {
		t.Fatal(err)
	}
	return etc
}

func TestSystemAccountsAuthenticateUsesBroker(t *testing.T) {
	b := &verifyBroker{result: authVerifyResult{Accepted: true}}
	a := NewSystemAccounts(b, writeEtc(t, "sudo:x:27:alice\n"))
	u, reason, ok := a.Authenticate(context.Background(), "alice", "pw")
	if !ok || reason != "" || u.Username != "alice" || len(u.Scopes) != len(auth.KnownScopes) {
		t.Fatalf("got %+v %q %v", u, reason, ok)
	}
	if b.op != "auth.verify" || b.args["username"] != "alice" || b.args["password"] != "pw" || b.actor.User != "alice" {
		t.Fatalf("sent %q %v %+v", b.op, b.args, b.actor)
	}
}

func TestSystemAccountsAuthenticateRefusals(t *testing.T) {
	etc := writeEtc(t, "sudo:x:27:alice\n")
	for name, b := range map[string]*verifyBroker{
		"refused":     {result: authVerifyResult{Reason: "password"}},
		"broker down": {err: errors.New("dial")},
	} {
		a := NewSystemAccounts(b, etc)
		if _, reason, ok := a.Authenticate(context.Background(), "alice", "pw"); ok || reason == "" {
			t.Errorf("%s: ok=%v reason=%q", name, ok, reason)
		}
	}
	if _, _, ok := NewSystemAccounts(nil, etc).Authenticate(context.Background(), "alice", "pw"); ok {
		t.Error("nil broker accepted")
	}
}

// Removing an account from the sudo group ends its access within the
// re-check interval.
func TestSystemAccountsLookupFollowsGroup(t *testing.T) {
	etc := writeEtc(t, "sudo:x:27:alice\n")
	a := NewSystemAccounts(nil, etc)
	now := time.Unix(1_700_000_000, 0)
	a.now = func() time.Time { return now }
	if u, ok := a.Lookup("alice"); !ok || len(u.Scopes) != len(auth.KnownScopes) {
		t.Fatal("admin refused")
	}
	// root passes the account rule (only an enabled root gets past the
	// broker's password check at sign-in).
	if u, ok := a.Lookup("root"); !ok || len(u.Scopes) != len(auth.KnownScopes) {
		t.Fatal("root refused by the account re-check")
	}
	if err := os.WriteFile(filepath.Join(etc, "group"), []byte("sudo:x:27:\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := a.Lookup("alice"); !ok {
		t.Fatal("cached answer not reused")
	}
	now = now.Add(accountRecheck)
	if _, ok := a.Lookup("alice"); ok {
		t.Fatal("removed admin still accepted")
	}
}

// Only an unreachable, busy or timed-out broker means "not checked" (503,
// not counted). Any other broker error is an ordinary refusal, so no input
// can provoke an uncounted answer (re-review finding 1).
func TestSystemAccountsBrokerErrorClasses(t *testing.T) {
	etc := writeEtc(t, "sudo:x:27:alice\n")
	for err, unchecked := range map[error]bool{
		errors.New("dial"):                        true,
		&proto.Error{Code: proto.CodeUnavailable}: true,
		&proto.Error{Code: proto.CodeBusy}:        true,
		&proto.Error{Code: proto.CodeTimeout}:     true,
		&proto.Error{Code: proto.CodeBadRequest}:  false,
		&proto.Error{Code: proto.CodeInternal}:    false,
	} {
		_, reason, ok := NewSystemAccounts(&verifyBroker{err: err}, etc).Authenticate(context.Background(), "alice", "pw")
		if ok || auth.NotChecked(reason) != unchecked {
			t.Errorf("%v: reason %q ok=%v", err, reason, ok)
		}
	}
}
