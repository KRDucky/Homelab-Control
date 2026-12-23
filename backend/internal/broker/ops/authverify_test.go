// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package ops

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"homelab-control/backend/internal/broker/proto"
	"homelab-control/backend/internal/broker/runner"
	. "homelab-control/backend/internal/broker/types"
)

type chkpwdCall struct {
	t        runner.RootTemplate
	password string
	user     string
}

// authEnv is a fake host: alice (sudo), bob (no admin group), dave
// (nologin) and root. good is alice's password; expiry is the chkexpiry exit.
func authEnv(t *testing.T, expiry int, fail error) (*Env, *[]chkpwdCall) {
	t.Helper()
	etc := t.TempDir()
	files := map[string]string{
		"passwd": "root:x:0:0::/root:/bin/bash\ntoor:x:0:0::/root:/bin/bash\nalice:x:1000:1000::/home/alice:/bin/bash\nbob:x:1001:1001::/home/bob:/bin/bash\ndave:x:1002:1002::/home/dave:/usr/sbin/nologin\n",
		"group":  "sudo:x:27:alice,dave,root\nalice:x:1000:\nbob:x:1001:\n",
	}
	for n, b := range files {
		if err := os.WriteFile(filepath.Join(etc, n), []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	calls := &[]chkpwdCall{}
	env := &Env{EtcDir: etc, Chkpwd: func(_ context.Context, tpl runner.RootTemplate, pw []byte, user string) (int, error) {
		*calls = append(*calls, chkpwdCall{tpl, string(pw), user})
		if fail != nil {
			return 0, fail
		}
		if tpl == runner.RootUnixChkpwdExpiry {
			return expiry, nil
		}
		if string(pw) == "correct horse" {
			return 0, nil
		}
		return 7, nil // PAM_AUTH_ERR
	}}
	old, oldLimit, oldUser := authMinDuration, authLimit, authUserLimit
	authMinDuration, authLimit = 0, &rateWindow{max: 1000, window: time.Minute}
	authUserLimit = &userRateWindows{max: 1000, window: time.Minute, users: map[string]*rateWindow{}}
	t.Cleanup(func() { authMinDuration, authLimit, authUserLimit = old, oldLimit, oldUser })
	return env, calls
}

func verify(t *testing.T, env *Env, user, pw string) (AuthVerifyResult, error) {
	t.Helper()
	raw, _ := json.Marshal(AuthVerifyArgs{Username: user, Password: pw})
	res, err := authVerify(context.Background(), env, raw)
	if err != nil {
		return AuthVerifyResult{}, err
	}
	return res.(AuthVerifyResult), nil
}

func TestAuthVerifyAcceptsAnAdministrator(t *testing.T) {
	env, calls := authEnv(t, 0, nil)
	r, err := verify(t, env, "alice", "correct horse")
	if err != nil || !r.Accepted || r.Reason != "" {
		t.Fatalf("%+v %v", r, err)
	}
	// The password goes to the verify template only; expiry gets none.
	if len(*calls) != 2 || (*calls)[0] != (chkpwdCall{runner.RootUnixChkpwdVerify, "correct horse", "alice"}) ||
		(*calls)[1] != (chkpwdCall{runner.RootUnixChkpwdExpiry, "", "alice"}) {
		t.Fatalf("%+v", *calls)
	}
}

func TestAuthVerifyRefusals(t *testing.T) {
	for _, c := range []struct {
		name, user, pw, reason string
		expiry, wantCalls      int
	}{
		{"wrong password", "alice", "wrong", AuthRefusedPassword, 0, 1},
		{"locked or expired", "alice", "correct horse", AuthRefusedExpired, 13, 2},
		{"not an administrator", "bob", "correct horse", AuthRefusedAccount, 0, 0},
		{"nologin shell", "dave", "correct horse", AuthRefusedAccount, 0, 0},
		// A locked root (Ubuntu): unix_chkpwd refuses the password.
		{"locked root", "root", "anything", AuthRefusedPassword, 0, 1},
		{"UID-0 alias", "toor", "correct horse", AuthRefusedAccount, 0, 0},
		{"unknown", "nobody", "correct horse", AuthRefusedAccount, 0, 0},
	} {
		env, calls := authEnv(t, c.expiry, nil)
		r, err := verify(t, env, c.user, c.pw)
		if err != nil || r.Accepted || r.Reason != c.reason || len(*calls) != c.wantCalls {
			t.Errorf("%s: %+v %v calls=%d", c.name, r, err, len(*calls))
		}
	}
}

// Fail closed: a unix_chkpwd that cannot run, an unreadable account file or
// a missing root handle is an error, never "accepted".
func TestAuthVerifyFailsClosed(t *testing.T) {
	// unix_chkpwd failing to run after the account check: an ordinary
	// refusal, never accepted, and the same kind of answer as for a name
	// that is not an administrator (fourth review 1).
	env, _ := authEnv(t, 0, errors.New("exec failed"))
	if r, err := verify(t, env, "alice", "correct horse"); err != nil || r.Accepted || r.Reason != AuthRefusedCheck {
		t.Fatalf("admin: %+v %v", r, err)
	}
	if r, err := verify(t, env, "bob", "correct horse"); err != nil || r.Accepted || r.Reason != AuthRefusedAccount {
		t.Fatalf("non-admin: %+v %v", r, err)
	}
	env, _ = authEnv(t, 0, nil)
	env.EtcDir = t.TempDir()
	if _, err := verify(t, env, "alice", "correct horse"); code(err) != proto.CodeUnavailable {
		t.Fatalf("%v", err)
	}
	// No way to check passwords at all: "unavailable" for every name alike,
	// decided before the account check.
	env, calls := authEnv(t, 0, nil)
	env.Chkpwd = nil
	for _, user := range []string{"alice", "bob", "nobody", "root"} {
		if _, err := verify(t, env, user, "correct horse"); code(err) != proto.CodeUnavailable {
			t.Fatalf("%s: %v", user, err)
		}
	}
	if len(*calls) != 0 {
		t.Fatal("ran without a handle")
	}
	for _, raw := range []string{`{}`, `{"username":"alice"}`, `{"username":"alice","password":"x","extra":1}`,
		`{"username":"alice","password":"` + strings.Repeat("x", 513) + `"}`} {
		if _, err := authVerify(context.Background(), env, json.RawMessage(raw)); code(err) != proto.CodeBadRequest {
			t.Errorf("%s: %v", raw, err)
		}
	}
}

func TestAuthVerifyRateLimitAndMinimumTime(t *testing.T) {
	env, calls := authEnv(t, 0, nil)
	authLimit = &rateWindow{max: 1, window: time.Minute}
	if r, _ := verify(t, env, "alice", "correct horse"); !r.Accepted {
		t.Fatal("first call refused")
	}
	if r, _ := verify(t, env, "alice", "correct horse"); r.Accepted || r.Reason != AuthRefusedLimited || len(*calls) != 2 {
		t.Fatalf("%+v calls=%d", r, len(*calls))
	}
	authLimit = &rateWindow{max: 10, window: time.Minute}
	// Per account: guesses against alice do not lock out root, and names
	// that are not administrators use up neither limit.
	authUserLimit = &userRateWindows{max: 1, window: time.Minute, users: map[string]*rateWindow{}}
	for i := 0; i < 20; i++ {
		verify(t, env, "nobody", "x")
	}
	if r, _ := verify(t, env, "alice", "wrong"); r.Reason != AuthRefusedPassword {
		t.Fatalf("alice first: %+v", r)
	}
	if r, _ := verify(t, env, "alice", "correct horse"); r.Reason != AuthRefusedLimited {
		t.Fatalf("alice second: %+v", r)
	}
	if r, _ := verify(t, env, "root", "correct horse"); !r.Accepted {
		t.Fatalf("root locked out by alice's limit: %+v", r)
	}
	authMinDuration = 80 * time.Millisecond
	start := time.Now()
	if r, _ := verify(t, env, "nobody", "x"); r.Accepted {
		t.Fatal("accepted")
	}
	if d := time.Since(start); d < 80*time.Millisecond {
		t.Fatalf("unknown account answered in %v", d)
	}
}

// The audit summary names the user only, never the password.
func TestAuthVerifyAuditArgsHoldNoSecret(t *testing.T) {
	raw, _ := json.Marshal(AuthVerifyArgs{Username: "alice", Password: "correct horse"})
	if got := authVerifyAuditArgs(raw); got != "user=alice" {
		t.Fatalf("%q", got)
	}
	op := Registry()["auth.verify"]
	if op.Scope != "" || op.Privilege != PrivRootExec || op.Admission != AdmissionAuth || op.Write != nil {
		t.Fatalf("%+v", op)
	}
}

// An enabled root account (Debian with a root password) signs in; hc-api
// flags and warns about it (owner 2026-12-21).
func TestAuthVerifyAcceptsEnabledRoot(t *testing.T) {
	env, calls := authEnv(t, 0, nil)
	r, err := verify(t, env, "root", "correct horse")
	if err != nil || !r.Accepted || len(*calls) != 2 || (*calls)[0].user != "root" {
		t.Fatalf("%+v %v %+v", r, err, *calls)
	}
}

// A NUL in the password is a bad request before the account check and the
// limits: it never runs unix_chkpwd and never uses up a limit, for an
// administrator name or any other (re-review finding 1).
func TestAuthVerifyRefusesNULFirst(t *testing.T) {
	env, calls := authEnv(t, 0, nil)
	authLimit = &rateWindow{max: 1, window: time.Minute}
	for _, user := range []string{"root", "alice", "nobody"} {
		raw, _ := json.Marshal(AuthVerifyArgs{Username: user, Password: "a\x00b"})
		if _, err := authVerify(context.Background(), env, raw); code(err) != proto.CodeBadRequest {
			t.Fatalf("%s: %v", user, err)
		}
	}
	if r, _ := verify(t, env, "alice", "correct horse"); !r.Accepted || len(*calls) != 2 {
		t.Fatalf("NUL requests used the limit or ran unix_chkpwd: %+v calls=%d", r, len(*calls))
	}
}

// After a correct password, a lock/expiry check that cannot run is an
// ordinary refusal, never "unavailable" (which would confirm the password).
func TestAuthVerifyExpiryCheckErrorIsARefusal(t *testing.T) {
	env, _ := authEnv(t, 0, nil)
	inner := env.Chkpwd
	env.Chkpwd = func(ctx context.Context, tpl runner.RootTemplate, pw []byte, user string) (int, error) {
		if tpl == runner.RootUnixChkpwdExpiry {
			return 0, errors.New("exec failed")
		}
		return inner(ctx, tpl, pw, user)
	}
	r, err := verify(t, env, "alice", "correct horse")
	if err != nil || r.Accepted || r.Reason != AuthRefusedCheck {
		t.Fatalf("%+v %v", r, err)
	}
}

// A refusal by the broker-wide limit gives the per-account token back.
func TestAuthVerifyGlobalRefusalRefundsUserToken(t *testing.T) {
	env, _ := authEnv(t, 0, nil)
	authUserLimit = &userRateWindows{max: 1, window: time.Minute, users: map[string]*rateWindow{}}
	authLimit = &rateWindow{max: 0, window: time.Minute}
	if r, _ := verify(t, env, "alice", "correct horse"); r.Reason != AuthRefusedLimited {
		t.Fatalf("%+v", r)
	}
	authLimit = &rateWindow{max: 10, window: time.Minute}
	if r, _ := verify(t, env, "alice", "correct horse"); !r.Accepted {
		t.Fatalf("per-account token not refunded: %+v", r)
	}
}

// The broker audit shows guesses apart from sign-ins (third review 3).
func TestAuthVerifyAuditResult(t *testing.T) {
	op := Registry()["auth.verify"]
	if op.AuditResult == nil ||
		op.AuditResult(AuthVerifyResult{Accepted: true}) != "result=accepted" ||
		op.AuditResult(AuthVerifyResult{Reason: AuthRefusedPassword}) != "result=password" ||
		op.AuditResult("other") != "" {
		t.Fatal("audit result classes")
	}
}
