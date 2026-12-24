// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package storageapply

import (
	"encoding/binary"
	"strings"
	"testing"
)

var fsTestUUID = []byte{0x3f, 0x1c, 0x2a, 0x9e, 0x44, 0x01, 0x4b, 0x7a, 0x8c, 0x3d, 0x00, 0x11, 0x22, 0x33, 0x44, 0x55}

const fsTestUUIDText = "3f1c2a9e-4401-4b7a-8c3d-001122334455"

func xfsSuperblock(uuid []byte) []byte {
	sb := make([]byte, superblockSize)
	copy(sb, "XFSB")
	binary.BigEndian.PutUint32(sb[4:], 4096) // sb_blocksize, ignored
	copy(sb[32:], uuid)
	return sb
}

func btrfsSuperblock(uuid []byte) []byte {
	sb := make([]byte, superblockSize)
	copy(sb[0x20:], uuid)
	copy(sb[0x40:], "_BHRfS_M")
	return sb
}

// reader serves the given superblocks by offset and zeros elsewhere.
func reader(sbs map[int64][]byte) func(int64) ([]byte, error) {
	return func(off int64) ([]byte, error) {
		if b, ok := sbs[off]; ok {
			return b, nil
		}
		return make([]byte, superblockSize), nil
	}
}

func TestDetectFS(t *testing.T) {
	for _, c := range []struct {
		name string
		sbs  map[int64][]byte
		fs   string
	}{
		{"ext4", map[int64][]byte{superblockOffset: superblock(ext4Magic, fsTestUUID)}, FSExt4},
		{"xfs", map[int64][]byte{xfsSuperblockOffset: xfsSuperblock(fsTestUUID)}, FSXFS},
		{"btrfs", map[int64][]byte{btrfsSuperblockOffset: btrfsSuperblock(fsTestUUID)}, FSBtrfs},
	} {
		fs, uuid, err := DetectFS(reader(c.sbs))
		if err != nil || fs != c.fs || uuid != fsTestUUIDText {
			t.Errorf("%s: %q %q %v", c.name, fs, uuid, err)
		}
	}
	for _, c := range []struct {
		name string
		sbs  map[int64][]byte
		want string
	}{
		{"nothing", nil, "no ext4, XFS or Btrfs"},
		{"ext4 magic, zero UUID", map[int64][]byte{superblockOffset: superblock(ext4Magic, make([]byte, 16))}, "ext4 filesystem has no UUID"},
		{"xfs magic, zero UUID", map[int64][]byte{xfsSuperblockOffset: xfsSuperblock(make([]byte, 16))}, "xfs filesystem has no UUID"},
		{"btrfs left over under xfs", map[int64][]byte{
			xfsSuperblockOffset: xfsSuperblock(fsTestUUID), btrfsSuperblockOffset: btrfsSuperblock(fsTestUUID)}, "more than one filesystem signature (xfs, btrfs)"},
		{"ext4 and btrfs", map[int64][]byte{
			superblockOffset: superblock(ext4Magic, fsTestUUID), btrfsSuperblockOffset: btrfsSuperblock(fsTestUUID)}, "more than one"},
		{"short read", map[int64][]byte{xfsSuperblockOffset: []byte("XFSB")}, "no ext4, XFS or Btrfs"},
	} {
		_, _, err := DetectFS(reader(c.sbs))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
}

func TestManagedLinePassNo(t *testing.T) {
	for fs, want := range map[string]string{
		FSExt4:  "UUID=" + fsTestUUIDText + " /mnt/data ext4 defaults,nofail,x-systemd.device-timeout=10s,x-homelab-control 0 2",
		FSXFS:   "UUID=" + fsTestUUIDText + " /mnt/data xfs defaults,nofail,x-systemd.device-timeout=10s,x-homelab-control 0 0",
		FSBtrfs: "UUID=" + fsTestUUIDText + " /mnt/data btrfs defaults,nofail,x-systemd.device-timeout=10s,x-homelab-control,ro 0 0",
	} {
		if got := ManagedLine(fs, fsTestUUIDText, "/mnt/data", fs == FSBtrfs); got != want {
			t.Errorf("%s:\n got %s\nwant %s", fs, got, want)
		}
	}
}

// An XFS disk mounts through the same plan: the line names xfs, pass 0, and
// the facts report the type the helper read.
func TestMountXFSThroughThePlan(t *testing.T) {
	h := newMountHost()
	h.sbs = map[int64][]byte{xfsSuperblockOffset: xfsSuperblock(fsTestUUID)}
	before := h.fstab
	r := mountThenApply(t, h, mountReq())
	if r.Outcome != OutcomeSucceeded || r.Facts.FSType != FSXFS {
		t.Fatalf("%+v", r)
	}
	if want := ManagedLine(FSXFS, fsTestUUIDText, "/mnt/data", false); h.fstab != before+want+"\n" {
		t.Errorf("fstab:\n%s", h.fstab)
	}
	h2 := newMountHost()
	h2.sbs = map[int64][]byte{xfsSuperblockOffset: xfsSuperblock(fsTestUUID), btrfsSuperblockOffset: btrfsSuperblock(fsTestUUID)}
	if r := Review(h2, mountReq()); r.Code != CodePolicy || !strings.Contains(r.Refused, "more than one filesystem signature") {
		t.Errorf("two signatures: %+v", r)
	}
}
