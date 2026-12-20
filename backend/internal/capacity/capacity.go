// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

// Package capacity estimates storage layouts from caller-supplied byte counts.
// It never inspects devices, runs commands or authorizes operations.
package capacity

import (
	"errors"
	"fmt"
	"math"
	"strings"
)

// Limits bound validation, result size and simulation work per call.
const (
	MaxDrives  = 256
	MaxGroups  = 32
	MaxStages  = 256
	MaxIDBytes = 128
)

// Blocking errors can be classified with errors.Is.
var (
	ErrInvalid     = errors.New("invalid storage layout")
	ErrUnsupported = errors.New("unsupported storage configuration")
	ErrOverflow    = errors.New("capacity exceeds uint64 bytes")
	ErrLimit       = errors.New("planning limit exceeded")
)

// Profile identifies both the backend and its data allocation policy.
type Profile string

const (
	ZFSMirror    Profile = "zfs/mirror"
	RAIDZ1       Profile = "zfs/raidz1"
	RAIDZ2       Profile = "zfs/raidz2"
	RAIDZ3       Profile = "zfs/raidz3"
	MDRAID0      Profile = "mdadm/raid0"
	MDRAID1      Profile = "mdadm/raid1"
	MDRAID5      Profile = "mdadm/raid5"
	MDRAID6      Profile = "mdadm/raid6"
	MDRAID10     Profile = "mdadm/raid10"
	BtrfsSingle  Profile = "btrfs/single"
	BtrfsRAID0   Profile = "btrfs/raid0"
	BtrfsRAID1   Profile = "btrfs/raid1"
	BtrfsRAID1C3 Profile = "btrfs/raid1c3"
	BtrfsRAID1C4 Profile = "btrfs/raid1c4"
	LVMLinear    Profile = "lvm2/linear"
	MergerFS     Profile = "mergerfs/pool"
	SnapRAID     Profile = "snapraid/data-parity"
)

// Drive.ID is an opaque, stable slot label, not a device path. Parity is
// only for dedicated SnapRAID parity disks. Distributed parity needs no flag.
type Drive struct {
	ID     string
	Bytes  uint64
	Parity bool
}

// Group describes a single allocation domain, e.g. a top-level ZFS data vdev.
type Group struct {
	Profile Profile
	Drives  []Drive
}

// Layout contains one group or several ZFS data vdevs in pool order.
type Layout []Group

// Capacity partitions raw bytes exactly, including rounding remainders.
type Capacity struct {
	RawBytes         uint64
	UsableBytes      uint64
	RedundancyBytes  uint64
	UnavailableBytes uint64
}

// GroupResult gives the fresh-layout estimate and required expansion work.
// Failures counts arbitrary simultaneous device losses within this group
// under the profile assumptions, not a guarantee of data recoverability.
type GroupResult struct {
	Capacity
	Profile     Profile
	Failures    int
	Protection  string
	Replacement string
	Expansion   string
	Warning     string
}

// Result is returned only for a valid layout. Pool protection is bounded
// by the weakest vdev. A zero error never indicates operational readiness.
type Result struct {
	Capacity
	Estimated bool
	Failures  int
	Groups    []GroupResult
}

// Calculate validates the whole layout before returning any estimate.
func Calculate(layout Layout) (Result, error) {
	if len(layout) == 0 {
		return Result{}, fmt.Errorf("%w: empty layout", ErrInvalid)
	}
	if len(layout) > MaxGroups {
		return Result{}, ErrLimit
	}
	count := 0
	for _, g := range layout {
		if len(g.Drives) > MaxDrives-count {
			return Result{}, ErrLimit
		}
		count += len(g.Drives)
	}
	ids := make(map[string]struct{}, count)
	result := Result{Estimated: true, Failures: MaxDrives, Groups: make([]GroupResult, len(layout))}
	for i, g := range layout {
		if len(layout) > 1 && !isZFS(g.Profile) {
			return Result{}, fmt.Errorf("%w: multiple groups require ZFS data vdevs", ErrUnsupported)
		}
		for j, d := range g.Drives {
			if !validID(d.ID) || d.Bytes == 0 {
				return Result{}, fmt.Errorf("%w: group %d drive %d needs a slot ID and positive size", ErrInvalid, i, j)
			}
			if _, ok := ids[d.ID]; ok {
				return Result{}, fmt.Errorf("%w: duplicate slot %q", ErrInvalid, d.ID)
			}
			ids[d.ID] = struct{}{}
			if d.Parity && g.Profile != SnapRAID {
				return Result{}, fmt.Errorf("%w: dedicated parity is SnapRAID-only", ErrInvalid)
			}
		}
		r, err := calculateGroup(g)
		if err != nil {
			return Result{}, fmt.Errorf("group %d: %w", i, err)
		}
		if r.RawBytes > math.MaxUint64-result.RawBytes {
			return Result{}, ErrOverflow
		}
		// Each component is nonnegative and bounded by its group's raw sum.
		result.RawBytes += r.RawBytes
		result.UsableBytes += r.UsableBytes
		result.RedundancyBytes += r.RedundancyBytes
		result.UnavailableBytes += r.UnavailableBytes
		result.Failures = min(result.Failures, r.Failures)
		result.Groups[i] = r
	}
	return result, nil
}

func isZFS(p Profile) bool {
	return p == ZFSMirror || p == RAIDZ1 || p == RAIDZ2 || p == RAIDZ3
}

func validID(id string) bool {
	return len(id) > 0 && len(id) <= MaxIDBytes && strings.TrimSpace(id) == id && !strings.ContainsAny(id, "/\x00\r\n")
}

// members holds the sufficient statistics for all supported layouts.
type members struct {
	smallest  uint64
	largest   [3]uint64
	parity    int
	parityMin uint64
}

func (m *members) add(d Drive) {
	if d.Parity {
		m.parity++
		m.parityMin = min(m.parityMin, d.Bytes)
		return
	}
	m.smallest = min(m.smallest, d.Bytes)
	v := d.Bytes
	for i, x := range m.largest {
		if v > x {
			m.largest[i], v = v, x
		}
	}
}

// A logical byte needs copies on distinct devices. Excluding the k largest
// devices leaves at least copies-k copies on the rest. The tightest bound
// is attainable for freely divisible data. Up to four copies need only the
// three largest sizes. This avoids both sorting and overflowing products.
func (m members) replicated(raw uint64, copies int) uint64 {
	available, usable := raw, raw/uint64(copies)
	for k := 1; k < copies; k++ {
		available -= m.largest[k-1]
		usable = min(usable, available/uint64(copies-k))
	}
	return usable
}

func calculateGroup(g Group) (GroupResult, error) {
	p, n := g.Profile, len(g.Drives)
	minWidth := 1
	switch p {
	case ZFSMirror, RAIDZ1, MDRAID0, MDRAID1, MDRAID10, BtrfsRAID0, BtrfsRAID1, SnapRAID:
		minWidth = 2
	case RAIDZ2, MDRAID5, BtrfsRAID1C3:
		minWidth = 3
	case RAIDZ3, MDRAID6, BtrfsRAID1C4:
		minWidth = 4
	case LVMLinear, MergerFS, BtrfsSingle:
	default:
		return GroupResult{}, ErrUnsupported
	}
	if n < minWidth {
		return GroupResult{}, fmt.Errorf("%w: %s needs at least %d drives", ErrInvalid, p, minWidth)
	}
	m := members{smallest: math.MaxUint64, parityMin: math.MaxUint64}
	r := GroupResult{Profile: p}
	for _, d := range g.Drives {
		if d.Bytes > math.MaxUint64-r.RawBytes {
			return GroupResult{}, ErrOverflow
		}
		r.RawBytes += d.Bytes
		m.add(d)
	}
	// For fixed widths, n*smallest <= the already checked sum. SnapRAID
	// instead counts data and parity explicitly below.
	switch p {
	case ZFSMirror, MDRAID1:
		r.Failures = n - 1
		r.Protection = "Every member holds a full copy. Additional replicas increase redundancy only."
	case RAIDZ1, RAIDZ2, RAIDZ3, MDRAID5, MDRAID6:
		r.Failures = 1
		if p == RAIDZ2 || p == MDRAID6 {
			r.Failures = 2
		}
		if p == RAIDZ3 {
			r.Failures = 3
		}
		r.Protection = "Distributed parity within this group. A further failure during rebuild can exceed protection."
	case MDRAID10:
		r.Failures = 1
		r.Protection = "Two near copies. Survival of additional failures depends on which copies are lost."
		r.UsableBytes = uint64(n) * m.smallest / 2
		r.RedundancyBytes = r.UsableBytes
	case MDRAID0, BtrfsSingle, BtrfsRAID0, LVMLinear, MergerFS:
		r.UsableBytes = r.RawBytes
		if p == BtrfsRAID0 {
			// At least two distinct devices per stripe. No more than half of
			// allocated data can come from the largest device.
			rest := r.RawBytes - m.largest[0]
			if m.largest[0] > rest {
				r.UsableBytes = rest + rest
			}
		}
	case BtrfsRAID1, BtrfsRAID1C3, BtrfsRAID1C4:
		copies := 2
		if p == BtrfsRAID1C3 {
			copies = 3
		}
		if p == BtrfsRAID1C4 {
			copies = 4
		}
		r.Failures = copies - 1
		r.Protection = "Data copies on distinct devices. Metadata and system profiles may provide less protection."
		r.UsableBytes = m.replicated(r.RawBytes, copies)
		r.RedundancyBytes = r.UsableBytes * uint64(copies-1)
	case SnapRAID:
		if m.parity == 0 || m.parity == n {
			return GroupResult{}, fmt.Errorf("%w: need both data and parity", ErrInvalid)
		}
		if m.parity > 6 {
			return GroupResult{}, fmt.Errorf("%w: more than six parity levels", ErrUnsupported)
		}
		if m.parityMin < m.largest[0] {
			return GroupResult{}, fmt.Errorf("%w: each parity drive needs at least %d bytes", ErrInvalid, m.largest[0])
		}
		r.Failures = m.parity
		r.Protection = "Snapshot parity requires a successful sync and retained content files. Changes since sync may be unrecoverable."
		for _, d := range g.Drives {
			if !d.Parity {
				r.UsableBytes += d.Bytes
			}
		}
		r.RedundancyBytes = uint64(m.parity) * m.largest[0]
	}
	if isZFS(p) || p == MDRAID1 || p == MDRAID5 || p == MDRAID6 {
		r.UsableBytes = uint64(n-r.Failures) * m.smallest
		r.RedundancyBytes = uint64(r.Failures) * m.smallest
	}
	r.UnavailableBytes = r.RawBytes - r.UsableBytes - r.RedundancyBytes
	if r.UnavailableBytes > 0 {
		r.Warning = "Some capacity is unavailable due to placement, unequal sizes or rounding."
		if p == SnapRAID {
			r.Warning = "Extra parity space cannot store data in this model."
		}
	}
	if r.Failures == 0 {
		r.Protection = "No redundancy. A lost member may make the entire layout unusable."
		if p == MergerFS {
			r.Protection = "No redundancy. Files remain on individual branches and must fit on one branch."
		}
		if r.Warning != "" {
			r.Warning += " "
		}
		r.Warning += "No protection against disk loss."
	}
	r.Replacement, r.Expansion = strategies(p)
	return r, nil
}

func strategies(p Profile) (string, string) {
	const zfs = "Replace one member at a time, complete each resilver, then verify autoexpand or explicitly expand each device. The smallest member limits this vdev."
	const md = "Replace in supported steps, verify each rebuild, grow the array and then grow upper layers."
	const bt = "Replace, verify the replacement and resize the filesystem device. Existing chunks may require a balance."
	switch p {
	case ZFSMirror:
		return zfs, "Add a complete mirror vdev for capacity. Losing any data vdev loses the pool."
	case RAIDZ1, RAIDZ2, RAIDZ3:
		return zfs, "Add a complete vdev, or verify RAIDZ expansion support and feature compatibility before widening. Old blocks retain their original parity ratio."
	case MDRAID0:
		return "Plan backup, recreation and restore. This estimate assumes Linux zoned striping across unequal members.", "Check supported reshape paths or recreate and restore. Never assume in-place growth."
	case MDRAID1:
		return md, "Increase the smallest members or migrate. More replicas alone do not add space."
	case MDRAID5, MDRAID6, MDRAID10:
		return md, "Check kernel and metadata reshape support, backup requirements and filesystem growth before adding members."
	case BtrfsSingle, BtrfsRAID0, BtrfsRAID1, BtrfsRAID1C3, BtrfsRAID1C4:
		return bt, "Add a device, then assess profile placement, free workspace and whether a balance is needed."
	case LVMLinear:
		return "Migrate allocated extents first or restore from backup. Resize the PV, extend the LV and grow the filesystem.", "Initialize a new PV, extend the volume group, allocate extents to the LV and grow upper layers."
	case MergerFS:
		return "Copy and verify branch data before replacing the mount. Check branch policy and reserved space.", "Provision and mount a branch, update pool configuration and verify placement. Existing data is not redistributed automatically."
	case SnapRAID:
		return "Upgrade undersized parity first, preserve content files, verify restored data and complete sync before relying on protection.", "Add data or parity in configuration, verify parity sizing and complete sync. New data is unprotected until synced."
	}
	panic("unhandled validated profile")
}
