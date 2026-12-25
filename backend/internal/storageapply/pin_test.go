// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package storageapply

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const pinByID = "/dev/disk/by-id/wwn-0x5000cca252c8d2a1"

// pinFixture is a tree with the by-id path as a plain file and processes whose
// open files the rdevs map names. A fixture cannot hold block devices, so the
// seams read device numbers from the maps.
type pinFixture struct {
	root   string
	rdevs  map[string]string // fixture path → device number
	target string            // device number the opened by-id file reports
}

func newPinFixture(t *testing.T) *pinFixture {
	t.Helper()
	f := &pinFixture{root: t.TempDir(), rdevs: map[string]string{}, target: "8:0"}
	if err := os.MkdirAll(filepath.Join(f.root, "dev/disk/by-id"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.root, pinByID), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.root, "proc"), 0o755); err != nil {
		t.Fatal(err)
	}
	oldFile, oldPath, oldProbe, oldWait := fileRdev, rdevOf, exclusiveProbe, openerWait
	t.Cleanup(func() { fileRdev, rdevOf, exclusiveProbe, openerWait = oldFile, oldPath, oldProbe, oldWait })
	fileRdev = func(*os.File) (string, bool, error) { return f.target, true, nil }
	rdevOf = func(p string) (string, bool, error) {
		r, ok := f.rdevs[p]
		return r, ok, nil
	}
	exclusiveProbe = func(*os.File) error { return nil }
	openerWait = 0
	return f
}

// process adds a process with one open file naming rdev.
func (f *pinFixture) process(t *testing.T, pid, comm, rdev string) string {
	t.Helper()
	dir := filepath.Join(f.root, "proc", pid)
	if err := os.MkdirAll(filepath.Join(dir, "fd"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "comm"), []byte(comm+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fd := filepath.Join(dir, "fd", "3")
	if err := os.WriteFile(fd, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	f.rdevs[fd] = rdev
	return fd
}

func (f *pinFixture) pin() (*os.File, error) {
	return Disks{Root: f.root}.Pin(pinByID, "8:0", []string{"8:1", "8:2"})
}

func TestPinReturnsTheReviewedDevice(t *testing.T) {
	f := newPinFixture(t)
	f.process(t, "4100", "sshd", "8:16") // another disk: not ours
	dev, err := f.pin()
	if err != nil {
		t.Fatal(err)
	}
	dev.Close()
}

func TestPinRefusesAnotherDevice(t *testing.T) {
	f := newPinFixture(t)
	f.target = "8:16" // the link now names another disk
	if _, err := f.pin(); RefusalCode(err) != CodeConflict || !strings.Contains(err.Error(), "names another device") {
		t.Fatalf("got %v", err)
	}
}

func TestPinRefusesAnExclusiveHolder(t *testing.T) {
	f := newPinFixture(t)
	exclusiveProbe = func(*os.File) error {
		return refuse(CodePolicy, "the kernel or another program holds the disk exclusively")
	}
	if _, err := f.pin(); RefusalCode(err) != CodePolicy {
		t.Fatalf("got %v", err)
	}
}

// A program that only has a partition open (no mount, no holder) is refused
// and named; its name is reduced to safe characters.
func TestPinRefusesAProgramWithThePartitionOpen(t *testing.T) {
	f := newPinFixture(t)
	f.process(t, "4242", "dd;rm -rf", "8:2")
	_, err := f.pin()
	if RefusalCode(err) != CodePolicy || !strings.Contains(err.Error(), "pid 4242 (ddrm-rf)") {
		t.Fatalf("got %v", err)
	}
}

// udev probes a disk right after its table changes: a holder that goes away
// within the retries does not refuse the write.
func TestPinWaitsOutABriefOpen(t *testing.T) {
	f := newPinFixture(t)
	f.process(t, "4300", "systemd-udevd", "8:0")
	seen := 0
	rdevOf = func(p string) (string, bool, error) {
		if p == filepath.Join(f.root, "proc/4300/fd/3") {
			if seen++; seen > 2 {
				return "", false, os.ErrNotExist
			}
			return "8:0", true, nil
		}
		r, ok := f.rdevs[p]
		return r, ok, nil
	}
	dev, err := f.pin()
	if err != nil {
		t.Fatal(err)
	}
	dev.Close()
	if seen < 3 {
		t.Fatalf("checked %d times", seen)
	}
}

func TestPinIgnoresItself(t *testing.T) {
	f := newPinFixture(t)
	if who, err := (Disks{Root: f.root}).openers(4242, map[string]bool{"8:0": true}, time.Now().Add(time.Minute)); err != nil || who != "" {
		t.Fatalf("empty: %q %v", who, err)
	}
	f.process(t, "4242", "hc-storage-apply", "8:0")
	if who, err := (Disks{Root: f.root}).openers(4242, map[string]bool{"8:0": true}, time.Now().Add(time.Minute)); err != nil || who != "" {
		t.Fatalf("self: %q %v", who, err)
	}
}

// A process whose open files cannot be read is not taken as free.
func TestPinRefusesWhenAProcessCannotBeChecked(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads any directory")
	}
	f := newPinFixture(t)
	f.process(t, "4500", "qemu", "8:32")
	dir := filepath.Join(f.root, "proc/4500/fd")
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	if _, err := f.pin(); RefusalCode(err) != CodeUnavailable || !strings.Contains(err.Error(), "process 4500") {
		t.Fatalf("got %v", err)
	}
}

// Apply runs nothing when the pin is refused, and closes the pinned device
// after the write and the read-back.
func TestApplyPinsTheDeviceForTheWrite(t *testing.T) {
	h := &FakeHost{PinErr: refuse(CodePolicy, "another program (pid 1 (dd)) has the disk open")}
	res := reviewThenApply(t, h, gptReq())
	if res.Code != CodePolicy || len(h.Runs) != 0 || h.Pins != 1 {
		t.Fatalf("refused pin: %+v runs=%d pins=%d", res, len(h.Runs), h.Pins)
	}
	h = &FakeHost{}
	if res := reviewThenApply(t, h, gptReq()); res.Outcome != OutcomeSucceeded {
		t.Fatalf("apply: %+v", res)
	}
	if h.Pins != 1 || len(h.Devs) != 1 {
		t.Fatalf("pins=%d", h.Pins)
	}
	if _, err := h.Devs[0].Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("pinned device left open: %v", err)
	}
}

// Council S2-pin finding 1: an open file whose check fails for a reason other
// than permission (EIO, ENOMEM) refuses the pin, and nothing runs. A file
// that vanished (the process exited) is still skipped.
func TestPinRefusesAnOpenFileThatCannotBeChecked(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{{"EIO", syscall.EIO}, {"ENOMEM", syscall.ENOMEM}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPinFixture(t)
			fd := f.process(t, "4600", "qemu", "8:32")
			rdevOf = func(p string) (string, bool, error) {
				if p == fd {
					return "", false, &fs.PathError{Op: "stat", Path: p, Err: tc.err}
				}
				return "", false, nil
			}
			dev, err := f.pin()
			if dev != nil || RefusalCode(err) != CodeUnavailable || !strings.Contains(err.Error(), "process 4600") || !strings.Contains(err.Error(), "nothing was written") {
				t.Fatalf("got %v %v", dev, err)
			}
		})
	}
	f := newPinFixture(t)
	fd := f.process(t, "4601", "dd", "8:32")
	rdevOf = func(p string) (string, bool, error) {
		if p == fd {
			return "", false, &fs.PathError{Op: "stat", Path: p, Err: syscall.ENOENT}
		}
		return "", false, nil
	}
	dev, err := f.pin()
	if err != nil || dev == nil {
		t.Fatalf("exited process: %v", err)
	}
	dev.Close()
}

// Apply runs no command when an open file cannot be checked.
func TestApplyRunsNothingWhenAnOpenFileCannotBeChecked(t *testing.T) {
	f := newPinFixture(t)
	fd := f.process(t, "4602", "qemu", "8:32")
	rdevOf = func(p string) (string, bool, error) {
		if p == fd {
			return "", false, &fs.PathError{Op: "stat", Path: p, Err: syscall.EIO}
		}
		return "", false, nil
	}
	_, pinErr := f.pin()
	for _, req := range []Request{gptReq(), mkfsReq()} {
		h := &FakeHost{PinErr: pinErr}
		res := reviewThenApply(t, h, req)
		if res.Code != CodeUnavailable || len(h.Runs) != 0 {
			t.Fatalf("%s: %+v runs=%d", req.Kind, res, len(h.Runs))
		}
	}
}

// Codex review of #239, finding 4 (and second pass): the scan reads a
// directory one batch at a time and stops at the first batch that passes the
// limit, holding nothing more; it also stops once its deadline has passed.
func TestEachEntryStopsAtTheFirstBatchPastTheLimit(t *testing.T) {
	dir := t.TempDir()
	for i := range 1000 {
		if err := os.WriteFile(filepath.Join(dir, strconv.Itoa(i)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	batches := 0
	old := readDirBatch
	t.Cleanup(func() { readDirBatch = old })
	readDirBatch = func(f *os.File, n int) ([]fs.DirEntry, error) {
		batches++
		if n > 256 {
			t.Errorf("batch of %d", n)
		}
		return old(f, n)
	}
	far := time.Now().Add(time.Minute)
	seen := 0
	err := eachEntry(dir, 100, far, func(string) (bool, error) { seen++; return false, nil })
	if !errors.Is(err, errTooMany) || batches != 1 || seen != 100 {
		t.Fatalf("limit: %v batches=%d seen=%d", err, batches, seen)
	}
	batches, seen = 0, 0
	if err := eachEntry(dir, 1000, far, func(string) (bool, error) { seen++; return false, nil }); err != nil || seen != 1000 || batches > 5 {
		t.Fatalf("at the limit: %v batches=%d seen=%d", err, batches, seen)
	}
	if err := eachEntry(dir, 1000, time.Now().Add(-time.Second), func(string) (bool, error) { return false, nil }); !errors.Is(err, errTooSlow) {
		t.Fatalf("deadline: %v", err)
	}

	f := newPinFixture(t)
	fdDir := filepath.Join(f.root, "proc/4700/fd")
	f.process(t, "4700", "many", "8:32")
	for i := range 300 {
		_ = os.WriteFile(filepath.Join(fdDir, strconv.Itoa(10+i)), nil, 0o600)
	}
	oldFDs := maxScanFDs
	maxScanFDs = 100
	t.Cleanup(func() { maxScanFDs = oldFDs })
	if _, err := f.pin(); RefusalCode(err) != CodeUnavailable || !strings.Contains(err.Error(), "too many open files") {
		t.Fatalf("over the fd limit: %v", err)
	}
	maxScanFDs = oldFDs
	oldTimeout := pinTimeout
	pinTimeout = -time.Second
	t.Cleanup(func() { pinTimeout = oldTimeout })
	if _, err := f.pin(); RefusalCode(err) != CodeUnavailable || !strings.Contains(err.Error(), "took too long") {
		t.Fatalf("past the deadline: %v", err)
	}
}

// thread adds thread tid of process pid with its own descriptor table holding
// one file that names rdev (unshare(CLONE_FILES)); the leader's table is
// empty.
func (f *pinFixture) thread(t *testing.T, pid, tid, comm, rdev string) {
	t.Helper()
	dir := filepath.Join(f.root, "proc", pid)
	for _, d := range []string{"fd", "task/" + pid + "/fd", "task/" + tid + "/fd"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(filepath.Join(dir, "comm"), []byte(comm+"\n"), 0o600)
	fd := filepath.Join(dir, "task", tid, "fd", "5")
	if err := os.WriteFile(fd, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	f.rdevs[fd] = rdev
}

// Codex review of #239 round 3, finding 2: a worker thread with a private
// descriptor table holding the partition is found although the leader's
// table is empty.
func TestPinFindsAThreadWithItsOwnFileTable(t *testing.T) {
	f := newPinFixture(t)
	f.thread(t, "4800", "4803", "worker", "8:2")
	if _, err := f.pin(); err == nil || RefusalCode(err) != CodePolicy || !strings.Contains(err.Error(), "pid 4800 (worker)") {
		t.Fatalf("got %v", err)
	}
	// The same thread on another disk is not a holder.
	g := newPinFixture(t)
	g.thread(t, "4800", "4803", "worker", "8:48")
	dev, err := g.pin()
	if err != nil {
		t.Fatal(err)
	}
	dev.Close()
}

// Codex review of #239 round 3, finding 5: every scan pass and wait shares
// one deadline, so the check never outlasts PinBudget however often an
// opener comes and goes.
func TestPinRetriesShareOneDeadline(t *testing.T) {
	f := newPinFixture(t)
	f.process(t, "4300", "systemd-udevd", "8:0")
	old, oldWait, oldRetries := pinTimeout, openerWait, openerRetries
	t.Cleanup(func() { pinTimeout, openerWait, openerRetries = old, oldWait, oldRetries })
	pinTimeout, openerWait, openerRetries = 120*time.Millisecond, 50*time.Millisecond, 100
	start := time.Now()
	_, err := f.pin()
	// A sleep that overruns on a busy machine ends in the scan's own
	// deadline refusal instead of the one that names the opener.
	if err == nil || (RefusalCode(err) != CodePolicy && !strings.Contains(err.Error(), "took too long")) {
		t.Fatalf("got %v", err)
	}
	// 100 retries of 50 ms would take 5 s without the shared deadline.
	if took := time.Since(start); took > time.Second {
		t.Fatalf("the check took %v, past its %v budget", took, pinTimeout)
	}
}
