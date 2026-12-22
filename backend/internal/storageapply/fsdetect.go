// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package storageapply

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"strings"
)

// The filesystems a managed mount accepts, read from their own superblocks:
// the helper never asks blkid or the inventory which filesystem a disk holds.
const (
	FSExt4  = "ext4"
	FSXFS   = "xfs"
	FSBtrfs = "btrfs"

	xfsSuperblockOffset   = 0     // XFS: the primary superblock is sector 0
	btrfsSuperblockOffset = 65536 // Btrfs: the primary superblock is at 64 KiB
)

var (
	xfsMagic   = []byte("XFSB")     // big-endian sb_magicnum at offset 0
	btrfsMagic = []byte("_BHRfS_M") // magic at 0x40 of the Btrfs superblock
)

// signature reads one filesystem's UUID from its superblock. matched is
// whether the magic is there; err is set when it is there but the UUID is
// unusable.
type signature struct {
	fs     string
	offset int64
	read   func(sb []byte) (uuid string, matched bool, err error)
}

var signatures = []signature{
	{FSExt4, superblockOffset, func(sb []byte) (string, bool, error) {
		if len(sb) < superblockSize || binary.LittleEndian.Uint16(sb[0x38:]) != ext4Magic {
			return "", false, nil
		}
		u, err := uuidText(sb[0x68:0x78])
		return u, true, err
	}},
	{FSXFS, xfsSuperblockOffset, func(sb []byte) (string, bool, error) {
		if len(sb) < superblockSize || !bytes.Equal(sb[0:4], xfsMagic) {
			return "", false, nil
		}
		u, err := uuidText(sb[32:48])
		return u, true, err
	}},
	{FSBtrfs, btrfsSuperblockOffset, func(sb []byte) (string, bool, error) {
		if len(sb) < superblockSize || !bytes.Equal(sb[0x40:0x48], btrfsMagic) {
			return "", false, nil
		}
		u, err := uuidText(sb[0x20:0x30])
		return u, true, err
	}},
}

// DetectFS returns the one filesystem whose superblock read finds, with its
// UUID. read returns the superblockSize bytes at an offset of the device. It
// refuses no signature, an unusable UUID, and more than one signature (a
// device reformatted without wiping keeps the old one; which mounts is then
// the kernel's guess, so neither is mounted).
func DetectFS(read func(offset int64) ([]byte, error)) (fs, uuid string, err error) {
	var found []string
	for _, s := range signatures {
		sb, err := read(s.offset)
		if err != nil {
			return "", "", err
		}
		u, matched, err := s.read(sb)
		switch {
		case !matched:
			continue
		case err != nil:
			return "", "", errors.New("the " + s.fs + " filesystem " + err.Error())
		}
		found = append(found, s.fs)
		fs, uuid = s.fs, u
	}
	switch len(found) {
	case 0:
		return "", "", errors.New("no ext4, XFS or Btrfs filesystem")
	case 1:
		return fs, uuid, nil
	}
	return "", "", errors.New("more than one filesystem signature (" + strings.Join(found, ", ") + ")")
}

// Signatures names every filesystem whose magic read finds, usable UUID or
// not. A format with mkfs.xfs or mkfs.btrfs (no -f) is refused at review when
// there is one: the tool would refuse it anyway, after the plan said it ran.
func Signatures(read func(offset int64) ([]byte, error)) ([]string, error) {
	var found []string
	for _, s := range signatures {
		sb, err := read(s.offset)
		if err != nil {
			return nil, err
		}
		if _, matched, _ := s.read(sb); matched {
			found = append(found, s.fs)
		}
	}
	return found, nil
}

// PassNo is the fstab fsck pass of a managed line: ext4 is checked at boot;
// XFS and Btrfs have no boot-time fsck (their fsck programs do nothing).
func PassNo(fs string) string {
	if fs == FSExt4 {
		return "2"
	}
	return "0"
}

func uuidText(u []byte) (string, error) {
	zero := true
	for _, x := range u {
		zero = zero && x == 0
	}
	if zero {
		return "", errors.New("has no UUID")
	}
	h := hex.EncodeToString(u)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32], nil
}
