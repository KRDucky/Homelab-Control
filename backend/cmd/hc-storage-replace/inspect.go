// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"syscall"

	"homelab-control/backend/internal/replaceplan"
	"homelab-control/backend/internal/storagetools"
)

// devRoot and sysBlock are test seams.
var (
	devRoot  = "/dev"
	sysBlock = "/sys/class/block"
)

const endBytes = 1 << 20

// inspectDisk reads the new disk itself rather than trusting lsblk and the
// udev database, which can miss end-of-disk labels or be stale:
//   - an O_EXCL open, which the kernel refuses (EBUSY) while the disk or any
//     of its partitions is mounted, swap, or held by md, device-mapper or ZFS;
//   - the first and last MiB, for leftover data no tool recognises;
//   - sysfs partitions and holders;
//   - wipefs --no-act, libblkid's direct scan for every known signature
//     (filesystems, RAID and ZFS labels, partition tables) at every offset.
//
// Nothing is written: the open is read-only and wipefs runs with --no-act.
func inspectDisk(ctx context.Context, kname string, run func(context.Context, []string) (int, string, error)) replaceplan.DeviceEvidence {
	var ev replaceplan.DeviceEvidence
	if !storagetools.KName.MatchString(kname) {
		ev.Err = "not a kernel device name"
		return ev
	}
	dev := filepath.Join(devRoot, kname)
	f, err := os.OpenFile(dev, os.O_RDONLY|syscall.O_EXCL, 0)
	switch {
	case errors.Is(err, syscall.EBUSY):
		ev.Busy = true
	case err != nil:
		ev.Err = "open: " + errors.Unwrap(err).Error()
		return ev
	default:
		nz, err := dataAtEnds(f)
		f.Close()
		if err != nil {
			ev.Err = "read: " + err.Error()
			return ev
		}
		ev.DataAtEnds = nz
	}
	base := filepath.Join(sysBlock, kname)
	if entries, err := os.ReadDir(base); err == nil {
		for _, e := range entries {
			if _, err := os.Stat(filepath.Join(base, e.Name(), "partition")); err == nil {
				ev.Partitions = append(ev.Partitions, e.Name())
			}
		}
	} else {
		ev.Err = "sysfs: " + kname + " is not listed"
		return ev
	}
	if hs, err := os.ReadDir(filepath.Join(base, "holders")); err == nil {
		for _, h := range hs {
			ev.Holders = append(ev.Holders, h.Name())
		}
	}
	sigs, err := wipefsSignatures(ctx, dev, run)
	if err != nil {
		ev.Err = err.Error()
		return ev
	}
	ev.Signatures = sigs
	return ev
}

// dataAtEnds reports whether the first or last MiB holds a non-zero byte.
func dataAtEnds(f *os.File) (bool, error) {
	size, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return false, err
	}
	buf := make([]byte, min(size, endBytes))
	for _, off := range []int64{0, max(size-endBytes, 0)} {
		if _, err := f.ReadAt(buf, off); err != nil && !errors.Is(err, io.EOF) {
			return false, err
		}
		if slices.ContainsFunc(buf, func(b byte) bool { return b != 0 }) {
			return true, nil
		}
	}
	return false, nil
}

// wipefsSignatures lists the signatures wipefs finds, as "type@offset".
// wipefs prints nothing when there are none.
func wipefsSignatures(ctx context.Context, dev string, run func(context.Context, []string) (int, string, error)) ([]string, error) {
	code, out, err := run(ctx, []string{"wipefs", "--no-act", "--json", dev})
	if err != nil || code != 0 {
		return nil, fmt.Errorf("wipefs could not scan the disk (status %d)", code)
	}
	if len(bytes.TrimSpace([]byte(out))) == 0 {
		return nil, nil
	}
	var r struct {
		Signatures []struct {
			Type   string `json:"type"`
			Offset string `json:"offset"`
		} `json:"signatures"`
	}
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		return nil, errors.New("wipefs output could not be read")
	}
	var sigs []string
	for _, s := range r.Signatures {
		sigs = append(sigs, s.Type+"@"+s.Offset)
	}
	return sigs, nil
}
