package runner_test

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"homelab-control/backend/internal/broker/ops"
	"homelab-control/backend/internal/broker/runner"
	"homelab-control/backend/internal/broker/types"
)

// The production auth.verify path (no Chkpwd override): a restricted root
// handle, Available, RunPassword for the password and Run for the expiry
// check, and a binary that disappears after Available is a counted refusal
// (fifth review 4).
func TestAuthVerifyThroughRestrictedRunner(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available")
	}
	etc := t.TempDir()
	os.WriteFile(filepath.Join(etc, "passwd"), []byte("alice:x:1000:1000::/home/alice:/bin/bash\n"), 0o644)
	os.WriteFile(filepath.Join(etc, "group"), []byte("alice:x:1000:\nsudo:x:27:alice\n"), 0o644)
	bin := t.TempDir()
	fake := filepath.Join(bin, "unix_chkpwd")
	// nonull: accept exactly "right" + NUL on stdin; chkexpiry: always fine.
	body := "#!/bin/sh\n[ \"$2\" = chkexpiry ] && exit 0\n" +
		"[ \"$(od -An -c | tr -d ' \\n')\" = 'right\\0' ] && exit 0\nexit 7\n"
	if err := os.WriteFile(fake, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	op := ops.Registry()["auth.verify"]
	call := func(user, pw string) types.AuthVerifyResult {
		t.Helper()
		env := &ops.Env{EtcDir: etc, RootExec: runner.FakeChkpwdRoot(t, fake)}
		raw, _ := json.Marshal(ops.AuthVerifyArgs{Username: user, Password: pw})
		res, err := op.Handle(context.Background(), env, raw)
		if err != nil {
			t.Fatalf("%s: %v", user, err)
		}
		return res.(types.AuthVerifyResult)
	}
	if r := call("alice", "right"); !r.Accepted {
		t.Fatalf("correct password: %+v", r)
	}
	if r := call("alice", "wrong"); r.Accepted || r.Reason != ops.AuthRefusedPassword {
		t.Fatalf("wrong password: %+v", r)
	}
	if r := call("bob", "right"); r.Accepted || r.Reason != ops.AuthRefusedAccount {
		t.Fatalf("unknown name: %+v", r)
	}
	// Not executable: unavailable for every name, before the account check.
	os.Chmod(fake, 0o644)
	for _, user := range []string{"alice", "bob"} {
		env := &ops.Env{EtcDir: etc, RootExec: runner.FakeChkpwdRoot(t, fake)}
		raw, _ := json.Marshal(ops.AuthVerifyArgs{Username: user, Password: "right"})
		if _, err := op.Handle(context.Background(), env, raw); err == nil {
			t.Fatalf("%s: non-executable unix_chkpwd was available", user)
		}
	}
}
