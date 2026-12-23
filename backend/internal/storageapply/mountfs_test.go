// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package storageapply

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

func mountTree(t *testing.T, mountinfo string) Disks {
	t.Helper()
	root := t.TempDir()
	for _, d := range []string{"etc", "mnt/empty", "mnt/full", "proc/self", "srv"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "mnt/full/x"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc", filepath.Join(root, "mnt/link")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "proc/self/mountinfo"), []byte(mountinfo), 0o600); err != nil {
		t.Fatal(err)
	}
	// The tree belongs to the test user, who stands in for root.
	old := trustedOwner
	trustedOwner = uint32(os.Getuid())
	t.Cleanup(func() { trustedOwner = old })
	return Disks{Root: root}
}

const fixtureMountinfo = `22 1 254:1 / / rw,relatime shared:1 - ext4 /dev/vda1 rw
40 22 8:17 / /srv/busy rw,relatime shared:9 - ext4 /dev/sdb1 rw
41 22 8:33 / /mnt/my\040disk ro,relatime shared:10 - ext4 /dev/sdc1 ro
42 22 8:49 / /srv/stack rw,relatime shared:11 - xfs /dev/sdd1 rw
43 42 8:65 / /srv/stack rw,relatime shared:12 - ext4 /dev/sde1 rw
44 22 0:52 / /srv/btrfs rw,relatime shared:13 - btrfs /dev/vdc rw,space_cache=v2
45 22 8:49 / /srv/xfs rw,relatime shared:14 - xfs /dev/vdd rw
46 22 0:54 / /srv/btrfs-gone rw,relatime shared:15 - btrfs /dev/vdz rw
`

func TestMountPointStates(t *testing.T) {
	d := mountTree(t, fixtureMountinfo)
	if create, err := d.MountPoint("/mnt/new"); err != nil || !create {
		t.Errorf("missing: %v %v", create, err)
	}
	if create, err := d.MountPoint("/mnt/empty"); err != nil || create {
		t.Errorf("empty dir: %v %v", create, err)
	}
	for p, code := range map[string]string{
		"/mnt/full": CodePolicy, "/mnt/link": CodePolicy, "/mnt/link/x": CodePolicy,
		"/mnt/a/b": CodePolicy, "/srv/busy": CodePolicy, "/home/x": CodeBadRequest,
	} {
		if p == "/srv/busy" {
			if err := os.MkdirAll(filepath.Join(d.Root, "srv/busy"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := d.MountPoint(p); RefusalCode(err) != code {
			t.Errorf("%s: %v", p, err)
		}
	}
}

func TestMountedAtReadsMountinfo(t *testing.T) {
	d := mountTree(t, fixtureMountinfo)
	if st, ok, err := d.MountedAt("/srv/busy"); err != nil || !ok || st != (MountState{"8:17", "ext4", false}) {
		t.Errorf("%+v %v %v", st, ok, err)
	}
	if st, ok, _ := d.MountedAt("/mnt/my disk"); !ok || st != (MountState{"8:33", "ext4", true}) {
		t.Errorf("escaped path: %+v %v", st, ok)
	}
	if _, ok, _ := d.MountedAt("/mnt/none"); ok {
		t.Error("found a mount that is not there")
	}
	// Codex review of #242, findings 2 and 5: a Btrfs mount (anonymous 0:n)
	// is resolved through its source; an XFS mount keeps field 3 even when its
	// source now leads elsewhere; an unresolvable Btrfs source stays 0:n.
	old := rdevOf
	t.Cleanup(func() { rdevOf = old })
	rdevOf = func(p string) (string, bool, error) {
		switch strings.TrimPrefix(p, d.Root) {
		case "/dev/vdc":
			return "254:32", true, nil
		case "/dev/vdd":
			return "254:48", true, nil
		}
		return "", false, os.ErrNotExist
	}
	if st, ok, err := d.MountedAt("/srv/btrfs"); err != nil || !ok || st != (MountState{"254:32", "btrfs", false}) {
		t.Errorf("btrfs: %+v %v %v", st, ok, err)
	}
	if st, ok, err := d.MountedAt("/srv/xfs"); err != nil || !ok || st != (MountState{"8:49", "xfs", false}) {
		t.Errorf("xfs: %+v %v %v", st, ok, err)
	}
	if st, ok, err := d.MountedAt("/srv/btrfs-gone"); err != nil || !ok || st != (MountState{"0:54", "btrfs", false}) {
		t.Errorf("btrfs, source gone: %+v %v %v", st, ok, err)
	}
	// Codex review of #240, finding 4: stacked mounts are refused.
	if _, _, err := d.MountedAt("/srv/stack"); RefusalCode(err) != CodePolicy {
		t.Errorf("stacked: %v", err)
	}
}

// Codex review of #240, findings 3 and 5: the write is refused when the table
// changed since it was read, keeps a restrictive mode, and the backup is
// root only.
func TestWriteFstabComparesAndKeepsTheMode(t *testing.T) {
	d := mountTree(t, fixtureMountinfo)
	if got, err := d.ReadFstab(); err != nil || got != "" {
		t.Fatalf("missing table: %q %v", got, err)
	}
	if err := d.WriteFstab("", "a / ext4 defaults 0 1\n"); err != nil {
		t.Fatal(err)
	}
	if err := d.WriteFstab("", "x / ext4 defaults 0 1\n"); RefusalCode(err) != CodeConflict {
		t.Fatalf("stale empty table: %v", err)
	}
	fstab := filepath.Join(d.Root, FstabPath)
	if err := os.Chmod(fstab, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := d.WriteFstab("a / ext4 defaults 0 1\n", "b / ext4 defaults 0 1\n"); err != nil {
		t.Fatal(err)
	}
	if err := d.WriteFstab("a / ext4 defaults 0 1\n", "c / ext4 defaults 0 1\n"); RefusalCode(err) != CodeConflict {
		t.Fatalf("stale table: %v", err)
	}
	cur, _ := os.ReadFile(fstab)
	bak, _ := os.ReadFile(filepath.Join(d.Root, FstabBackup))
	fi, _ := os.Stat(fstab)
	bi, _ := os.Stat(filepath.Join(d.Root, FstabBackup))
	if string(cur) != "b / ext4 defaults 0 1\n" || string(bak) != "a / ext4 defaults 0 1\n" || fi.Mode().Perm() != 0o600 || bi.Mode().Perm() != 0o600 {
		t.Errorf("table %q backup %q modes %v %v", cur, bak, fi.Mode(), bi.Mode())
	}
}

// Codex review of #240, finding 2: a mount point under a directory others can
// write is refused, at review and when the directory is made.
func TestMountPointRefusesUntrustedParents(t *testing.T) {
	d := mountTree(t, fixtureMountinfo)
	if err := os.Mkdir(filepath.Join(d.Root, "mnt/shared"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(d.Root, "mnt/shared"), 0o777); err != nil {
		t.Fatal(err)
	}
	if _, err := d.MountPoint("/mnt/shared/x"); RefusalCode(err) != CodePolicy || !strings.Contains(err.Error(), "writable by other users") {
		t.Fatalf("world-writable parent: %v", err)
	}
	if err := d.MakeDir("/mnt/shared/x"); err == nil {
		t.Fatal("made a directory under a world-writable parent")
	}
	if err := os.Chmod(filepath.Join(d.Root, "mnt"), 0o775); err != nil {
		t.Fatal(err)
	}
	if _, err := d.MountPoint("/mnt/new"); RefusalCode(err) != CodePolicy {
		t.Fatalf("group-writable /mnt: %v", err)
	}
	trustedOwner++
	if err := os.Chmod(filepath.Join(d.Root, "mnt"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := d.MountPoint("/mnt/new"); RefusalCode(err) != CodePolicy {
		t.Fatalf("/mnt owned by someone else: %v", err)
	}
}

// Codex review of #240, finding 8: only EOF proves a mount point empty.
func TestMountPointRefusesAnUnreadableDirectory(t *testing.T) {
	d := mountTree(t, fixtureMountinfo)
	old := readDirNames
	t.Cleanup(func() { readDirNames = old })
	readDirNames = func(*os.File, int) ([]string, error) { return nil, syscall.EIO }
	if _, err := d.MountPoint("/mnt/empty"); err == nil || RefusalCode(err) != CodeUnavailable {
		t.Fatalf("read error taken as empty: %v", err)
	}
}

func TestMakeAndRemoveDir(t *testing.T) {
	d := mountTree(t, fixtureMountinfo)
	if err := d.MakeDir("/mnt/new"); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(d.Root, "mnt/new"))
	if err != nil || fi.Mode().Perm() != 0o755 {
		t.Fatalf("%v %v", fi, err)
	}
	if err := d.RemoveDir("/mnt/full"); err == nil {
		t.Error("removed a directory with files")
	}
	if err := d.RemoveDir("/mnt/new"); err != nil {
		t.Error(err)
	}
	if err := d.MakeDir("/etc/x"); err == nil {
		t.Error("made a directory outside /mnt and /srv")
	}
}

// UUIDHolders reads every block device's superblocks, as blkid does: it
// finds each copy of the UUID, skips empty devices and refuses an unreadable
// one.
func TestUUIDHoldersReadsEveryBlockDevice(t *testing.T) {
	d := mountTree(t, fixtureMountinfo)
	uuid := []byte{0x3f, 0x1c, 0x2a, 0x9e, 0x44, 0x01, 0x4b, 0x7a, 0x8c, 0x3d, 0x00, 0x11, 0x22, 0x33, 0x44, 0x55}
	other := []byte{0x11, 0x1c, 0x2a, 0x9e, 0x44, 0x01, 0x4b, 0x7a, 0x8c, 0x3d, 0x00, 0x11, 0x22, 0x33, 0x44, 0x55}
	img := func(off int64, sb []byte) []byte {
		b := make([]byte, 128<<10)
		copy(b[off:], sb)
		return b
	}
	dev := func(name, rdev string, size string, data []byte) {
		sys := filepath.Join(d.Root, "sys/class/block", name)
		if err := os.MkdirAll(sys, 0o755); err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(sys, "dev"), []byte(rdev+"\n"), 0o600)
		os.WriteFile(filepath.Join(sys, "size"), []byte(size+"\n"), 0o600)
		node := filepath.Join(d.Root, "dev", strings.ReplaceAll(name, "!", "/"))
		os.MkdirAll(filepath.Dir(node), 0o755)
		if data != nil {
			if err := os.WriteFile(node, data, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	dev("vdb", "254:16", "256", img(superblockOffset, superblock(ext4Magic, uuid)))
	dev("vdc1", "254:33", "256", img(xfsSuperblockOffset, xfsSuperblock(uuid)))
	dev("cciss!c0d0", "104:0", "256", img(btrfsSuperblockOffset, btrfsSuperblock(uuid)))
	dev("vdd", "254:48", "256", img(superblockOffset, superblock(ext4Magic, other)))
	dev("sr0", "11:0", "0", nil) // no medium
	got, err := d.UUIDHolders("3F1C2A9E-4401-4B7A-8C3D-001122334455")
	slices.Sort(got)
	if err != nil || !slices.Equal(got, []string{"104:0", "254:16", "254:33"}) {
		t.Fatalf("%v %v", got, err)
	}
	// A device the sandbox does not let the helper open (here mode 000) is
	// found through udev's record; without one it is passed over.
	udev := func(rdev, text string) {
		os.MkdirAll(filepath.Join(d.Root, "run/udev/data"), 0o755)
		if err := os.WriteFile(filepath.Join(d.Root, "run/udev/data/b"+rdev), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	dev("loop0", "7:0", "256", img(superblockOffset, superblock(ext4Magic, uuid)))
	dev("md0", "9:0", "256", img(superblockOffset, superblock(ext4Magic, uuid)))
	for _, n := range []string{"loop0", "md0"} {
		if err := os.Chmod(filepath.Join(d.Root, "dev", n), 0); err != nil {
			t.Fatal(err)
		}
	}
	udev("7:0", "S:disk/by-uuid/3f1c2a9e-4401-4b7a-8c3d-001122334455\nE:ID_FS_TYPE=ext4\nE:ID_FS_UUID=3f1c2a9e-4401-4b7a-8c3d-001122334455\n")
	udev("254:48", "E:ID_FS_UUID=3f1c2a9e-4401-4b7a-8c3d-001122334455\n") // udev's record, superblock since changed
	got, err = d.UUIDHolders("3f1c2a9e-4401-4b7a-8c3d-001122334455")
	slices.Sort(got)
	if err != nil || !slices.Equal(got, []string{"104:0", "254:16", "254:33", "254:48", "7:0"}) {
		t.Fatalf("with udev: %v %v", got, err)
	}
	// Any other read error refuses (a directory stands in for a failing disk).
	os.MkdirAll(filepath.Join(d.Root, "dev/sde"), 0o755)
	dev("sde", "8:64", "256", nil)
	if _, err := d.UUIDHolders("3f1c2a9e-4401-4b7a-8c3d-001122334455"); err == nil || RefusalCode(err) != CodeUnavailable {
		t.Fatalf("unreadable device: %v", err)
	}
}
