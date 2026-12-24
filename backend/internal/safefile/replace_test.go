// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package safefile

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"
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
		if err != nil {
			t.Errorf("%s: %v", p, err)
			continue
		}
		if fi.Mode().Perm() != 0o600 || string(b) != want {
			t.Errorf("%s: %v %q", p, fi.Mode().Perm(), b)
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

// Codex review of #240 round 2: a writer holding the directory lock past
// LockTimeout makes Replace give up with ErrBusy, not wait without bound.
func TestReplaceGivesUpOnAHeldLock(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "fstab")
	if err := os.WriteFile(path, []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	holder, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	if err := syscall.Flock(int(holder.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	old := LockTimeout
	LockTimeout = 100 * time.Millisecond
	t.Cleanup(func() { LockTimeout = old })
	start := time.Now()
	if err := Replace(path, "", []byte("a\n"), []byte("b\n"), 1<<10); !errors.Is(err, ErrBusy) {
		t.Fatalf("got %v", err)
	}
	if took := time.Since(start); took > time.Second {
		t.Fatalf("waited %v", took)
	}
	if err := Remove(path, []byte("a\n"), 1<<10); !errors.Is(err, ErrBusy) {
		t.Fatalf("remove: %v", err)
	}
	if b, _ := os.ReadFile(path); string(b) != "a\n" {
		t.Fatalf("written: %q", b)
	}
}

// A change by a program that skips the lock, made after the first compare
// and the backup, is caught by the compare right before the rename.
func TestReplaceComparesAgainBeforeTheRename(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "fstab")
	os.WriteFile(path, []byte("a\n"), 0o644)
	beforeCheck = func() { os.WriteFile(path, []byte("edited\n"), 0o644) }
	t.Cleanup(func() { beforeCheck = func() {} })
	if err := Replace(path, filepath.Join(dir, "fstab.bak"), []byte("a\n"), []byte("b\n"), 1<<10); !errors.Is(err, ErrChanged) {
		t.Fatalf("got %v", err)
	}
	if b, _ := os.ReadFile(path); string(b) != "edited\n" {
		t.Fatalf("the edit was overwritten: %q", b)
	}
	if m, _ := filepath.Glob(filepath.Join(dir, ".fstab.hc-*")); len(m) != 0 {
		t.Fatalf("temporary files left: %v", m)
	}
}

// Remove deletes the file only while it holds what the caller wrote.
func TestRemoveIsConditional(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "fstab")
	os.WriteFile(path, []byte("mine\n"), 0o644)
	if err := Remove(path, []byte("other\n"), 1<<10); !errors.Is(err, ErrChanged) {
		t.Fatalf("changed: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal("removed a changed file")
	}
	if err := Remove(path, []byte("mine\n"), 1<<10); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("not removed")
	}
}

// A failed directory flush after the rename says the file was replaced; one
// while writing the backup does not, because path is then untouched.
func TestReplaceReportsAFailedFlush(t *testing.T) {
	real := syncDir
	t.Cleanup(func() { syncDir = real })
	syncDir = func(string) error { return syscall.EIO }
	path := filepath.Join(t.TempDir(), "fstab")
	if err := os.WriteFile(path, []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := Replace(path, path+".bak", []byte("a\n"), []byte("b\n"), 1<<20)
	if b, _ := os.ReadFile(path); err == nil || errors.Is(err, ErrUnsynced) || string(b) != "a\n" {
		t.Errorf("backup flush: %v %q", err, b)
	}
	err = Replace(path, "", []byte("a\n"), []byte("b\n"), 1<<20)
	if b, _ := os.ReadFile(path); !errors.Is(err, ErrUnsynced) || string(b) != "b\n" {
		t.Errorf("file flush: %v %q", err, b)
	}
	if err := Remove(path, []byte("b\n"), 1<<20); !errors.Is(err, ErrUnsynced) {
		t.Errorf("remove flush: %v", err)
	}
}
