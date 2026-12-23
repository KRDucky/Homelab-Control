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
	maxScanFDs   = 1 << 20
)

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
	for try := 0; ; try++ {
		who, err := d.openers(os.Getpid(), want)
		if err != nil {
			return fail(err)
		}
		if who == "" {
			return f, nil
		}
		if try >= openerRetries {
			return fail(refuse(CodePolicy, "another program ("+who+") has the disk open; close it and review again. Nothing was written"))
		}
		time.Sleep(openerWait)
	}
}

// openers names the first process other than self with one of want open
// ("pid 123 (dd)"), or "" when none has. A process whose open files cannot
// be read makes the check fail: an unchecked holder is not a free disk.
func (d Disks) openers(self int, want map[string]bool) (string, error) {
	proc := d.path("/proc")
	tooManyProcs := refuse(CodeUnavailable, "too many processes to check which one has the disk open; nothing was written")
	tooManyFDs := refuse(CodeUnavailable, "too many open files to check which program has the disk open; nothing was written")
	// /proc itself lists pids and some 70 fixed entries.
	entries, err := readDirBounded(proc, maxScanProcs+256)
	switch {
	case errors.Is(err, errTooMany):
		return "", tooManyProcs
	case err != nil:
		return "", unreadable("process list")
	}
	procs, fds := 0, 0
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 0 || pid == self {
			continue
		}
		if procs++; procs > maxScanProcs {
			return "", tooManyProcs
		}
		dir := proc + "/" + e.Name() + "/fd"
		links, err := readDirBounded(dir, maxScanFDs-fds)
		switch {
		case errors.Is(err, errTooMany):
			return "", tooManyFDs
		case errors.Is(err, fs.ErrNotExist):
			continue // exited
		case err != nil:
			return "", refuse(CodeUnavailable, "could not check the open files of process "+e.Name()+"; nothing was written")
		}
		for _, l := range links {
			if fds++; fds > maxScanFDs {
				return "", tooManyFDs
			}
			rdev, ok, err := rdevOf(dir + "/" + l.Name())
			switch {
			case errors.Is(err, fs.ErrNotExist):
				continue // closed, or the process exited
			case err != nil:
				// EACCES, EIO, ENOMEM...: an open file that could not be
				// checked is not a free disk.
				return "", refuse(CodeUnavailable, "could not check the open files of process "+e.Name()+"; nothing was written")
			}
			if ok && want[rdev] {
				return "pid " + e.Name() + " (" + d.comm(e.Name()) + ")", nil
			}
		}
	}
	return "", nil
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

var errTooMany = errors.New("too many entries")

// readDirBounded lists at most limit entries of dir, unsorted, reading in
// batches so a huge directory is refused before it is held in memory.
func readDirBounded(dir string, limit int) ([]fs.DirEntry, error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []fs.DirEntry
	for {
		batch, err := f.ReadDir(256)
		out = append(out, batch...)
		if len(out) > limit {
			return nil, errTooMany
		}
		if errors.Is(err, io.EOF) || (err == nil && len(batch) == 0) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
	}
}
