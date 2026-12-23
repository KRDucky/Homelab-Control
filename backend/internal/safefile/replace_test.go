// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package safefile

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// Codex review of #240, findings 3 and 5: a replacement is refused when the
// file changed since it was read, keeps a restrictive mode, and backs up to a
// root-only file.
func TestReplaceComparesAndKeepsTheMode(t *testing.T) {
	dir := t.TempDir()
	path, bak := filepath.Join(dir, "fstab"), filepath.Join(dir, "fstab.bak")
	if err := os.WriteFile(path, []byte("old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Replace(path, bak, []byte("stale\n"), []byte("new\n"), 1<<20); !errors.Is(err, ErrChanged) {
		t.Fatalf("stale expected: %v", err)
	}
	if b, _ := os.ReadFile(path); string(b) != "old\n" {
		t.Fatalf("written despite the change: %q", b)
	}
	if err := Replace(path, bak, []byte("old\n"), []byte("new\n"), 1<<20); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]string{path: "new\n", bak: "old\n"} {
		fi, err := os.Stat(p)
		b, _ := os.ReadFile(p)
		if err != nil || fi.Mode().Perm() != 0o600 || string(b) != want {
			t.Errorf("%s: %v %v %q", p, err, fi.Mode().Perm(), b)
		}
	}
	// A world-readable file stays world-readable; the backup does not.
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Replace(path, bak, []byte("new\n"), []byte("newer\n"), 1<<20); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o644 {
		t.Errorf("mode %v", fi.Mode().Perm())
	}
	if fi, _ := os.Stat(bak); fi.Mode().Perm() != 0o600 {
		t.Errorf("backup mode %v", fi.Mode().Perm())
	}
	// Absent file: nil expected creates it 0644; a non-nil expected is stale.
	fresh := filepath.Join(dir, "absent")
	if err := Replace(fresh, "", []byte("x"), []byte("y"), 1<<20); !errors.Is(err, ErrChanged) {
		t.Fatalf("absent with expected: %v", err)
	}
	if err := Replace(fresh, "", nil, []byte("y"), 1<<20); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(fresh); fi.Mode().Perm() != 0o644 {
		t.Errorf("new file mode %v", fi.Mode().Perm())
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".*hc-*")); len(left) != 0 {
		t.Errorf("temporary files left: %v", left)
	}
}

// Two writers that read the same version: exactly one wins, the other is told
// the file changed.
func TestReplaceSerializesWriters(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "fstab")
	if err := os.WriteFile(path, []byte("v0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = Replace(path, "", []byte("v0\n"), []byte{byte('a' + i), '\n'}, 1<<20)
		}(i)
	}
	wg.Wait()
	won := 0
	for _, err := range errs {
		switch {
		case err == nil:
			won++
		case !errors.Is(err, ErrChanged):
			t.Fatalf("unexpected: %v", err)
		}
	}
	if won != 1 {
		t.Fatalf("%d writers won", won)
	}
}
