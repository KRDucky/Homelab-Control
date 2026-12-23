// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package storageapply

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"os"
)

// A storage stack member has no mount and, while its pool, volume group or
// array is not running, no holders either: a ZFS pool member never has one.
// The helper therefore reads the labels itself, read-only, on the disk and
// each of its partitions, and refuses a write to any device that carries one.
// It does not tell an exported or destroyed pool from a live one: both refuse.

const (
	zfsLabelSize = 256 << 10
	zfsNVOffset  = 16 << 10 // the label's name-value list (112 KiB)
	zfsNVSize    = 112 << 10
	mdMagic      = 0xa92b4efc // at most 4*112 KiB + 2 KiB + 24 bytes are read per device
)

// member opens one /dev node read-only and looks for a stack label.
func (d Disks) member(node string) (string, error) {
	f, err := os.OpenFile(d.path(node), os.O_RDONLY, 0)
	if err != nil {
		return "", unreadable("labels")
	}
	defer f.Close()
	size, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return "", unreadable("labels")
	}
	m, err := memberLabel(f, size)
	if err != nil {
		return "", unreadable("labels")
	}
	return m, nil
}

// memberLabel looks for the label of a ZFS pool member (the name-value list of
// any of the four vdev labels names pool_guid, is_spare or is_l2cache), an LVM2 physical volume
// (LABELONE with type LVM2 001 in one of the first four sectors), an md array
// member (the superblock magic at the 0.90, 1.0, 1.1 or 1.2 offset) or a device
// of a multi-device Btrfs filesystem (the superblock magic at 64 KiB with a
// device count other than one). A single-device Btrfs is a plain filesystem,
// mounted and formatted like ext4 and XFS. Offsets beyond the device are skipped.
func memberLabel(r io.ReaderAt, size int64) (string, error) {
	read := func(off, n int64) ([]byte, error) {
		if off < 0 || off+n > size {
			return nil, nil
		}
		b := make([]byte, n)
		if _, err := r.ReadAt(b, off); err != nil && !(errors.Is(err, io.EOF) && off+n == size) {
			return nil, err
		}
		return b, nil
	}
	end := size &^ (zfsLabelSize - 1)
	for _, label := range []int64{0, zfsLabelSize, end - 2*zfsLabelSize, end - zfsLabelSize} {
		b, err := read(label+zfsNVOffset, zfsNVSize)
		if err != nil {
			return "", err
		}
		// Pool members name pool_guid; hot spares and cache (L2ARC) devices
		// carry is_spare or is_l2cache instead.
		if bytes.Contains(b, []byte("pool_guid")) || bytes.Contains(b, []byte("is_spare")) || bytes.Contains(b, []byte("is_l2cache")) {
			return "ZFS pool", nil
		}
	}
	b, err := read(0, 2048)
	if err != nil {
		return "", err
	}
	for s := 0; s+32 <= len(b); s += 512 {
		if bytes.Equal(b[s:s+8], []byte("LABELONE")) && bytes.Equal(b[s+24:s+32], []byte("LVM2 001")) {
			return "LVM physical volume", nil
		}
	}
	sectors := size / 512
	for _, off := range []int64{0, 4096, ((sectors - 16) &^ 7) * 512, (size &^ (64<<10 - 1)) - 64<<10} {
		b, err := read(off, 4)
		if err != nil {
			return "", err
		}
		if b != nil && binary.LittleEndian.Uint32(b) == mdMagic {
			return "md array", nil
		}
	}
	b, err = read(64<<10, 0x90)
	if err != nil {
		return "", err
	}
	if b != nil && bytes.Equal(b[0x40:0x48], []byte("_BHRfS_M")) && binary.LittleEndian.Uint64(b[0x88:0x90]) != 1 {
		return "multi-device Btrfs", nil
	}
	return "", nil
}

// signature opens one /dev node read-only and names a filesystem, header or
// partition table on it (fsSignature).
func (d Disks) signature(node string) (string, error) {
	f, err := os.OpenFile(d.path(node), os.O_RDONLY, 0)
	if err != nil {
		return "", unreadable("signatures")
	}
	defer f.Close()
	size, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return "", unreadable("signatures")
	}
	sig, err := fsSignature(f, size)
	if err != nil {
		return "", unreadable("signatures")
	}
	return sig, nil
}

// fsSignature looks in the first 1 MiB for the magic of the filesystems and
// headers a disk commonly carries: ext2/3/4, XFS, Btrfs, LUKS, Linux swap,
// ISO 9660, a GPT, and an MBR or boot sector (also FAT and NTFS). Any read
// error is returned: an unread disk is not blank. Offsets beyond the device
// are skipped.
func fsSignature(r io.ReaderAt, size int64) (string, error) {
	n := int64(1 << 20)
	if size < n {
		n = size
	}
	b := make([]byte, n)
	if _, err := r.ReadAt(b, 0); err != nil && !(errors.Is(err, io.EOF) && n == size) {
		return "", err
	}
	at := func(off int, magic string) bool {
		return off+len(magic) <= len(b) && string(b[off:off+len(magic)]) == magic
	}
	switch {
	case at(0x438, "\x53\xef"):
		return "an ext2/3/4 filesystem", nil
	case at(0, "XFSB"):
		return "an XFS filesystem", nil
	case at(0x10040, "_BHRfS_M"):
		return "a Btrfs filesystem", nil
	case at(0, "LUKS\xba\xbe"), at(0, "SKUL\xba\xbe"):
		return "a LUKS header", nil
	case at(4096-10, "SWAPSPACE2"), at(4096-10, "SWAP-SPACE"):
		return "a swap area", nil
	case at(0x8001, "CD001"):
		return "an ISO 9660 filesystem", nil
	case at(512, "EFI PART"):
		return "a GPT partition table", nil
	case at(510, "\x55\xaa"):
		return "an MBR or boot sector", nil
	}
	return "", nil
}
