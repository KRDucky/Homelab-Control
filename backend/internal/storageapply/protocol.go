// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

// Package storageapply is the protocol, closed grammar and planner of
// hc-storage-apply, the storage write helper (ADR 0019). The broker validates
// the request, issues the plan token, takes the locks and journals; it holds no
// device access. The helper re-reads the disk on every call (review, the check
// just before exec, and the read-back) and runs only argv that ValidArgv
// accepts. This package does no I/O of its own: the helper passes in a Host.
package storageapply

import (
	"time"

	"homelab-control/backend/internal/partplan"
)

// ProtocolVersion is the broker <-> hc-storage-apply protocol version.
const ProtocolVersion = 1

// Modes.
const (
	ModeReview = "review"
	ModeApply  = "apply"
)

// Kinds. Each is a reviewed amendment to ADR 0019.
const (
	// KindPartitionGPT writes one GPT label from a reviewed layout
	// (sfdisk --wipe=always --wipe-partitions=always -- <whole-disk by-id>).
	KindPartitionGPT = "partition.gpt"
	// KindMkfsExt4 formats one by-id path (mkfs.ext4 -q -- <by-id>).
	KindMkfsExt4 = "fs.mkfs.ext4"
	// KindMkfsXFS formats one by-id path (mkfs.xfs -q -- <by-id>).
	KindMkfsXFS = "fs.mkfs.xfs"
	// KindMkfsBtrfs formats one by-id path as a single-device Btrfs
	// (mkfs.btrfs -q -- <by-id>).
	KindMkfsBtrfs = "fs.mkfs.btrfs"
	// KindMountExt4 adds one managed /etc/fstab line for an ext4, XFS or
	// Btrfs disk or partition (the helper reads which from the superblocks)
	// and has systemd mount it (systemctl start -- <path>.mount). The name
	// predates XFS and Btrfs and is kept on the wire.
	KindMountExt4 = "fs.mount.ext4"
	// KindUnmount stops a managed mount and removes its /etc/fstab line.
	KindUnmount = "fs.unmount"
	// KindLVMRAIDCreate creates PVs on blank whole disks, one tagged volume
	// group and one RAID logical volume, and can attach one blank SSD as a
	// cache volume (S3).
	KindLVMRAIDCreate = "lvm.raid.create"
)

// MountKind reports whether kind changes mounts rather than writing a disk.
func MountKind(kind string) bool { return kind == KindMountExt4 || kind == KindUnmount }

// Refusal codes. The broker maps them to its own error codes.
const (
	CodeBadRequest  = "bad_request"
	CodePolicy      = "policy_denied"
	CodeConflict    = "conflict"
	CodeUnavailable = "unavailable"
)

// Device names the one disk or partition an action writes. The broker has
// already checked that the by-id name agrees with the persist identity.
type Device struct {
	ByID          string `json:"by_id"`
	IdentityKind  string `json:"identity_kind"`
	IdentityValue string `json:"identity_value"`
}

// Partition is the reviewed layout of KindPartitionGPT.
type Partition struct {
	DiskBytes uint64           `json:"disk_bytes"`
	Parts     []partplan.Slice `json:"parts"`
}

// Mount is the mount point of KindMountExt4 and KindUnmount.
type Mount struct {
	Path     string `json:"path"`
	ReadOnly bool   `json:"read_only,omitempty"`
}

// LVM is the reviewed layout of KindLVMRAIDCreate.
type LVM struct {
	VG      string   `json:"vg"`
	LV      string   `json:"lv"`
	Profile string   `json:"profile"` // raid1, raid5, raid6, raid10
	Disks   []Device `json:"disks"`
	// Cache is an optional blank SSD attached as an LVM cache volume.
	Cache     *Device `json:"cache,omitempty"`
	Writeback bool    `json:"writeback,omitempty"`
}

// LVMFacts is what review computed for KindLVMRAIDCreate.
type LVMFacts struct {
	Extents     uint64   `json:"extents"`
	UsableBytes uint64   `json:"usable_bytes"`
	DiskPE      []uint64 `json:"disk_pe"`
	CachePE     uint64   `json:"cache_pe,omitempty"`
	LVUUID      string   `json:"lv_uuid,omitempty"`
}

// Request asks the helper to review or apply one action. Apply carries the
// digest the review returned; the helper applies only when a fresh review
// gives the same digest.
type Request struct {
	Version   int        `json:"version"`
	Mode      string     `json:"mode"`
	Kind      string     `json:"kind"`
	Device    Device     `json:"device"`
	Partition *Partition `json:"partition,omitempty"`
	Mount     *Mount     `json:"mount,omitempty"`
	LVM       *LVM       `json:"lvm,omitempty"`
	Digest    string     `json:"digest,omitempty"`
}

// Facts are what the helper read from the disk.
type Facts struct {
	Rdev       string `json:"rdev,omitempty"`
	SectorSize uint64 `json:"sector_size,omitempty"`
	DiskBytes  uint64 `json:"disk_bytes,omitempty"`
	// Mount kinds: the filesystem UUID, the systemd unit and the fstab line.
	FSType    string `json:"fs_type,omitempty"`
	FSUUID    string `json:"fs_uuid,omitempty"`
	MountUnit string `json:"mount_unit,omitempty"`
	FstabLine string `json:"fstab_line,omitempty"`
	// lvm.raid.create.
	LVM *LVMFacts `json:"lvm,omitempty"`
}

// Result is the helper's answer.
//
// A review answers Facts and Digest, or Refused with Code. An apply that
// Refused ran nothing. Otherwise Outcome is succeeded, failed (nothing ran) or
// uncertain (the command may have written), and Message says what is known.
type Result struct {
	Version    int        `json:"version"`
	Code       string     `json:"code,omitempty"`
	Refused    string     `json:"refused,omitempty"`
	Facts      Facts      `json:"facts"`
	Digest     string     `json:"digest,omitempty"`
	Outcome    string     `json:"outcome,omitempty"`
	Message    string     `json:"message,omitempty"`
	ExitCode   *int       `json:"exit_code,omitempty"`
	Partitions int        `json:"partitions,omitempty"`
	StartedAt  *time.Time `json:"started_at,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

// Outcomes, the same words as the broker's operation journal.
const (
	OutcomeSucceeded = "succeeded"
	OutcomeFailed    = "failed"
	OutcomeUncertain = "uncertain"
)

// MkfsTool is the format command of a format kind, or "" for any other kind.
func MkfsTool(kind string) string {
	return map[string]string{KindMkfsExt4: "mkfs.ext4", KindMkfsXFS: "mkfs.xfs", KindMkfsBtrfs: "mkfs.btrfs"}[kind]
}
