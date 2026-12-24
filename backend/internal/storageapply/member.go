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
	"strings"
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

// signature names what a disk carries: first from its own first 1 MiB
// (fsSignature), then from udev's probe record (/run/udev/data/b<rdev>),
// where blkid has named every filesystem, RAID member and partition table
// it knows. A disk udev has no record of is not taken as blank (independent
// review, #241 round 2).
func (d Disks) signature(node, rdev string) (string, error) {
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
	if err == nil && sig == "" {
		sig, err = laterHeaders(f, size)
	}
	if err != nil {
		return "", unreadable("signatures")
	}
	if sig != "" {
		return sig, nil
	}
	text, err := readText(d.path("/run/udev/data/b"+rdev), 1<<16)
	if errors.Is(err, os.ErrNotExist) {
		return "content udev has not probed (no udev record)", nil
	}
	if err != nil {
		return "", unreadable("udev record")
	}
	for _, line := range strings.Split(text, "\n") {
		for _, key := range []string{"E:ID_FS_TYPE=", "E:ID_PART_TABLE_TYPE="} {
			if v, ok := strings.CutPrefix(line, key); ok && strings.TrimSpace(v) != "" {
				return "a " + safeLabel(strings.TrimSpace(v)) + " signature (found by udev)", nil
			}
		}
	}
	return "", nil
}

// safeLabel keeps a udev value to letters, digits, '_' and '-' (at most 32).
func safeLabel(v string) string {
	var b strings.Builder
	for _, r := range v {
		if b.Len() >= 32 {
			break
		}
		if r == '_' || r == '-' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// laterHeaders looks past the first 1 MiB for the second copies of headers
// whose first copy is gone: the LUKS2 secondary header at 1, 2 or 4 MiB, and
// the backup GPT in the last sector (512 or 4096 bytes), which blkid ignores
// without a protective MBR, so udev would call such a disk blank.
func laterHeaders(r io.ReaderAt, size int64) (string, error) {
	for _, off := range []int64{1 << 20, 2 << 20, 4 << 20} {
		if size < off+6 {
			break
		}
		b := make([]byte, 6)
		if _, err := r.ReadAt(b, off); err != nil {
			return "", err
		}
		if string(b) == "SKUL\xba\xbe" {
			return "a LUKS header", nil
		}
	}
	for _, sector := range []int64{512, 4096} {
		if size < 2*sector {
			continue
		}
		b := make([]byte, 8)
		if _, err := r.ReadAt(b, size-sector); err != nil {
			return "", err
		}
		if string(b) == "EFI PART" {
			return "a backup GPT partition table", nil
		}
	}
	return "", nil
}

// fsSignature looks in the first 1 MiB for the magic of the filesystems and
// headers a disk commonly carries: F2FS, ext2/3/4, XFS, Btrfs, LUKS, Linux
// swap, ReiserFS, JFS, bcache,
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
	for page := 4096; page <= 65536; page *= 2 { // swap: end of the first page
		if at(page-10, "SWAPSPACE2") || at(page-10, "SWAP-SPACE") {
			return "a swap area", nil
		}
	}
	for off := 0x4000; off < len(b); off *= 2 { // LUKS2 secondary header
		if at(off, "SKUL\xba\xbe") {
			return "a LUKS header", nil
		}
	}
	switch {
	case at(0x400, "\x10\x20\xf5\xf2"):
		return "an F2FS filesystem", nil
	case at(0x438, "\x53\xef"):
		return "an ext2/3/4 filesystem", nil
	case at(0, "XFSB"):
		return "an XFS filesystem", nil
	case at(0x10040, "_BHRfS_M"):
		return "a Btrfs filesystem", nil
	case at(0, "LUKS\xba\xbe"), at(0, "SKUL\xba\xbe"):
		return "a LUKS header", nil
	case at(0x10034, "ReIsEr"):
		return "a ReiserFS filesystem", nil
	case at(0x8000, "JFS1"):
		return "a JFS filesystem", nil
	case at(0x1018, "\xc6\x85\x73\xf6\x4e\x1a\x45\xca\x82\x65\xf5\x7f\x48\xba\x6d\x81"):
		return "a bcache superblock", nil
	case at(0x8001, "CD001"):
		return "an ISO 9660 filesystem", nil
	case at(512, "EFI PART"):
		return "a GPT partition table", nil
	case at(510, "\x55\xaa"):
		return "an MBR or boot sector", nil
	}
	return "", nil
}

func (d Disks) DevExists(name string) (bool, error) {
	_, err := os.Lstat(d.path("/dev/" + name))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, unreadable("/dev/" + name)
	}
	return true, nil
}
