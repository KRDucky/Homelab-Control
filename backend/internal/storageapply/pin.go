// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package storageapply

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// C-3-1: the reviewed device is opened once, after the last review, and that
// open file is what the tool writes (as /dev/fd/3). A by-id link that changes
// after the check can no longer send the write to another disk. Before the
// tool starts the helper also refuses a device another program holds, either
// exclusively (kernel claim, O_EXCL opener) or by a plain open file.

// Bounds of the open-file scan, so a host with very many processes or files
// cannot make the helper run unbounded. Variables only so tests can lower them.
var (
	maxScanProcs = 1 << 16
	maxScanFDs   = 1 << 22
	// pinTimeout bounds the whole open-file check: every scan pass and the
	// waits between them share one deadline.
	pinTimeout = 30 * time.Second
)

// PinBudget is the longest the open-file check can take. A caller's budget
// for an apply adds it to the tool's own timeout.
func PinBudget() time.Duration { return pinTimeout }

// openerRetries and openerWait ride over a short open by udev, which probes a
// disk right after its partition table changes.
var (
	openerRetries = 3
	openerWait    = 300 * time.Millisecond
)

// rdevOf reads the device number a path names (following links). A test seam:
// a fixture tree cannot hold real block devices.
var rdevOf = func(path string) (string, bool, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return "", false, err
	}
	if fi.Mode()&os.ModeDevice == 0 || fi.Mode()&os.ModeCharDevice != 0 {
		return "", false, nil
	}
	rdev, ok := linuxRdev(fi)
	return rdev, ok, nil
}

// fileRdev reads the device number of the open file itself. A test seam.
var fileRdev = func(f *os.File) (string, bool, error) {
	fi, err := f.Stat()
	if err != nil {
		return "", false, err
	}
	if fi.Mode()&os.ModeDevice == 0 || fi.Mode()&os.ModeCharDevice != 0 {
		return "", false, nil
	}
	rdev, ok := linuxRdev(fi)
	return rdev, ok, nil
}

// exclusiveProbe reopens the pinned file with O_EXCL and closes it again. The
// kernel refuses that (EBUSY) while the device is mounted, swap, an array or
// device-mapper member, or held by another O_EXCL opener. A test seam.
var exclusiveProbe = func(f *os.File) error {
	g, err := os.OpenFile("/proc/self/fd/"+strconv.Itoa(int(f.Fd())), os.O_RDONLY|syscall.O_EXCL|syscall.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, syscall.EBUSY) {
			return refuse(CodePolicy, "the kernel or another program holds the disk exclusively (mounted, swap, an array member or another write); nothing was written")
		}
		return refuse(CodeUnavailable, "the disk could not be opened for the exclusive check; nothing was written")
	}
	return g.Close()
}

// Pin opens byID, checks that it is still the reviewed device (rdev) and that
// no other program has it or a related device open, and returns the open file.
// The caller closes it after the write and its read-back.
func (d Disks) Pin(byID, rdev string, related []string) (*os.File, error) {
	f, err := os.OpenFile(d.path(byID), os.O_RDONLY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, refuse(CodeUnavailable, "the disk could not be opened; nothing was written")
	}
	fail := func(err error) (*os.File, error) { f.Close(); return nil, err }
	got, ok, err := fileRdev(f)
	if err != nil || !ok || got != rdev {
		return fail(refuse(CodeConflict, "the by-id path now names another device; nothing was written"))
	}
	if err := exclusiveProbe(f); err != nil {
		return fail(err)
	}
	want := map[string]bool{rdev: true}
	for _, r := range related {
		want[r] = true
	}
	deadline := time.Now().Add(pinTimeout)
	for try := 0; ; try++ {
		who, err := d.openers(os.Getpid(), want, deadline)
		if err != nil {
			return fail(err)
		}
		if who == "" {
			return f, nil
		}
		if try >= openerRetries || time.Now().Add(openerWait).After(deadline) {
			return fail(refuse(CodePolicy, "another program ("+who+") has the disk open; close it and review again. Nothing was written"))
		}
		time.Sleep(openerWait)
	}
}

// openers names the first process other than self with one of want open
// ("pid 123 (dd)"), or "" when none has. A process whose open files cannot
// be read makes the check fail: an unchecked holder is not a free disk.
// Every thread's descriptor table is read (/proc/<pid>/task/<tid>/fd): a
// thread may have its own table (unshare(CLONE_FILES)), which /proc/<pid>/fd
// does not show.
func (d Disks) openers(self int, want map[string]bool, deadline time.Time) (string, error) {
	proc := d.path("/proc")
	tooManyProcs := refuse(CodeUnavailable, "too many processes to check which one has the disk open; nothing was written")
	tooManyFDs := refuse(CodeUnavailable, "too many open files to check which program has the disk open; nothing was written")
	tooSlow := refuse(CodeUnavailable, "checking which program has the disk open took too long; nothing was written")
	procs, fds := 0, 0
	who := ""
	// /proc itself lists pids and some 70 fixed entries.
	err := eachEntry(proc, maxScanProcs+256, deadline, func(name string) (bool, error) {
		pid, err := strconv.Atoi(name)
		if err != nil || pid <= 0 || pid == self {
			return false, nil
		}
		if procs++; procs > maxScanProcs {
			return true, tooManyProcs
		}
		cantCheck := refuse(CodeUnavailable, "could not check the open files of process "+name+"; nothing was written")
		scanFDs := func(dir string) error {
			return eachEntry(dir, maxScanFDs-fds, deadline, func(fd string) (bool, error) {
				if fds++; fds > maxScanFDs {
					return true, tooManyFDs
				}
				rdev, ok, err := rdevOf(dir + "/" + fd)
				switch {
				case errors.Is(err, fs.ErrNotExist):
					return false, nil // closed, or the thread exited
				case err != nil:
					// EACCES, EIO, ENOMEM...: an open file that could not
					// be checked is not a free disk.
					return true, cantCheck
				}
				if ok && want[rdev] {
					who = "pid " + name + " (" + d.comm(name) + ")"
					return true, nil
				}
				return false, nil
			})
		}
		tasks := proc + "/" + name + "/task"
		if _, serr := os.Stat(tasks); errors.Is(serr, fs.ErrNotExist) {
			// The process exited (every live process has task/), or a
			// fixture without threads.
			err = scanFDs(proc + "/" + name + "/fd")
		} else {
			err = eachEntry(tasks, maxScanProcs, deadline, func(tid string) (bool, error) {
				if _, cerr := strconv.Atoi(tid); cerr != nil {
					return false, nil
				}
				ferr := scanFDs(tasks + "/" + tid + "/fd")
				if errors.Is(ferr, fs.ErrNotExist) {
					return false, nil // the thread exited
				}
				return who != "", ferr
			})
		}
		switch {
		case errors.Is(err, errTooMany):
			return true, tooManyFDs
		case errors.Is(err, errTooSlow):
			return true, tooSlow
		case errors.Is(err, fs.ErrNotExist):
			return false, nil // exited
		case isRefusal(err):
			return true, err
		case err != nil:
			return true, cantCheck
		}
		return who != "", nil
	})
	switch {
	case errors.Is(err, errTooMany):
		return "", tooManyProcs
	case errors.Is(err, errTooSlow):
		return "", tooSlow
	case isRefusal(err):
		return "", err
	case err != nil:
		return "", unreadable("process list")
	}
	return who, nil
}

// comm is a process's short name, reduced to safe characters for a message.
func (d Disks) comm(pid string) string {
	raw, err := readText(d.path("/proc/"+pid+"/comm"), 64)
	if err != nil {
		return "unknown"
	}
	out := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-' {
			return r
		}
		return -1
	}, strings.TrimSpace(raw))
	if out == "" || len(out) > 16 {
		return "unknown"
	}
	return out
}

var (
	errTooMany = errors.New("too many entries")
	errTooSlow = errors.New("scan deadline passed")
)

// readDirBatch reads the next entries of an open directory. A test seam.
var readDirBatch = func(f *os.File, n int) ([]fs.DirEntry, error) { return f.ReadDir(n) }

// eachEntry calls fn for the entries of dir, unsorted, reading 256 at a time
// and holding only the current batch. It stops when fn says so or returns an
// error, after limit entries (errTooMany), or once the deadline has passed
// (errTooSlow), checked between batches.
func eachEntry(dir string, limit int, deadline time.Time, fn func(name string) (bool, error)) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	seen := 0
	for {
		if time.Now().After(deadline) {
			return errTooSlow
		}
		batch, err := readDirBatch(f, 256)
		for _, e := range batch {
			if seen++; seen > limit {
				return errTooMany
			}
			if stop, ferr := fn(e.Name()); ferr != nil || stop {
				return ferr
			}
		}
		if errors.Is(err, io.EOF) || (err == nil && len(batch) == 0) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func isRefusal(err error) bool {
	var r *refusal
	return errors.As(err, &r)
}
