// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package storageapply

import (
	"errors"
	"maps"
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
47 22 0:52 / /mnt/alias rw - btrfs /dev/vdc rw
48 33 0:52 / /mnt/alias rw - btrfs /dev/vdc rw
49 22 0:52 / /mnt/conflict rw - btrfs /dev/vdc rw
50 33 0:52 / /mnt/conflict rw - btrfs /dev/vdd rw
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
	if st, ok, err := d.MountedAt("/srv/busy"); err != nil || !ok || st != (MountState{ID: "40", Rdev: "8:17", Root: "/", FSType: "ext4"}) {
		t.Errorf("%+v %v %v", st, ok, err)
	}
	if st, ok, _ := d.MountedAt("/mnt/my disk"); !ok || st != (MountState{ID: "41", Rdev: "8:33", Root: "/", FSType: "ext4", ReadOnly: true}) {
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
	if st, ok, err := d.MountedAt("/srv/btrfs"); err != nil || !ok || st != (MountState{ID: "44", Rdev: "254:32", Root: "/", FSType: "btrfs"}) {
		t.Errorf("btrfs: %+v %v %v", st, ok, err)
	}
	// Compare resolved Btrfs devices, not just the anonymous field 3.
	if st, ok, err := d.MountedAt("/mnt/alias"); err != nil || !ok || st != (MountState{ID: "47,48", Rdev: "254:32", Root: "/", FSType: "btrfs"}) {
		t.Errorf("duplicate Btrfs mount: %+v %v %v", st, ok, err)
	}
	if _, ok, err := d.MountedAt("/mnt/conflict"); ok || RefusalCode(err) != CodePolicy {
		t.Errorf("different Btrfs devices: %v %v", ok, err)
	}
	if st, ok, err := d.MountedAt("/srv/xfs"); err != nil || !ok || st != (MountState{ID: "45", Rdev: "8:49", Root: "/", FSType: "xfs"}) {
		t.Errorf("xfs: %+v %v %v", st, ok, err)
	}
	if st, ok, err := d.MountedAt("/srv/btrfs-gone"); err != nil || !ok || st != (MountState{ID: "46", Rdev: "0:54", Root: "/", FSType: "btrfs"}) {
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
	if _, err := d.MakeDir("/mnt/shared/x"); err == nil {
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
	id, err := d.MakeDir("/mnt/new")
	if err != nil || id == "" {
		t.Fatal(id, err)
	}
	fi, err := os.Stat(filepath.Join(d.Root, "mnt/new"))
	if err != nil || fi.Mode().Perm() != 0o755 {
		t.Fatalf("%v %v", fi, err)
	}
	full, _ := os.Stat(filepath.Join(d.Root, "mnt/full"))
	if err := d.RemoveDir("/mnt/full", dirID(full)); err == nil {
		t.Error("removed a directory with files")
	}
	// Codex review of #240 round 2: a directory swapped in at the path is
	// not the one the helper made, and stays.
	if err := os.Remove(filepath.Join(d.Root, "mnt/new")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(d.Root, "mnt/new"), 0o755); err != nil {
		t.Fatal(err)
	}
	other, _ := os.Stat(filepath.Join(d.Root, "mnt/new"))
	if dirID(other) == id {
		t.Skip("the filesystem reused the inode")
	}
	if err := d.RemoveDir("/mnt/new", id); err == nil {
		t.Error("removed a directory the helper did not make")
	}
	if err := d.RemoveDir("/mnt/new", dirID(other)); err != nil {
		t.Error(err)
	}
	if _, err := d.MakeDir("/etc/x"); err == nil {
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
	// judged by udev's record alone; without one the scan refuses (fails
	// closed, Codex review of #242 round 2).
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
	if _, err := d.UUIDHolders("3f1c2a9e-4401-4b7a-8c3d-001122334455"); err == nil || RefusalCode(err) != CodeUnavailable {
		t.Fatalf("md0 unreadable with no udev record: %v", err)
	}
	udev("9:0", "E:ID_FS_TYPE=linux_raid_member\n") // probed: no such UUID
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

// Codex review of #240 round 2: a MakeDir that fails after creating the
// directory removes it again, so a failed result means nothing changed.
func TestMakeDirUndoesAFailedSetUp(t *testing.T) {
	d := mountTree(t, fixtureMountinfo)
	old := dirChmod
	t.Cleanup(func() { dirChmod = old })
	dirChmod = func(*os.File, os.FileMode) error { return syscall.EIO }
	if _, err := d.MakeDir("/mnt/new"); err == nil || errors.Is(err, errDirLeft) {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Stat(filepath.Join(d.Root, "mnt/new")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("directory left: %v", err)
	}
}

// blockTree adds block devices to d: name → size, rdev, superblock content
// (nil: no node), udev record (""=none).
type blockDev struct {
	size, rdev, udev string
	sb               []byte
	unreadable       bool // the helper may not open the node (EPERM)
}

func blockTree(t *testing.T, d Disks, devs map[string]blockDev) {
	t.Helper()
	for _, dir := range []string{"sys/class/block", "dev", "run/udev/data"} {
		if err := os.MkdirAll(filepath.Join(d.Root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, b := range devs {
		sys := filepath.Join(d.Root, "sys/class/block", name)
		os.MkdirAll(sys, 0o755)
		if b.size != "" {
			os.WriteFile(filepath.Join(sys, "size"), []byte(b.size+"\n"), 0o644)
		}
		os.WriteFile(filepath.Join(sys, "dev"), []byte(b.rdev+"\n"), 0o644)
		if b.udev != "" {
			os.WriteFile(filepath.Join(d.Root, "run/udev/data/b"+b.rdev), []byte(b.udev), 0o644)
		}
		if b.sb != nil {
			node := filepath.Join(d.Root, "dev", name)
			img := make([]byte, superblockOffset+superblockSize)
			copy(img[superblockOffset:], b.sb)
			os.WriteFile(node, img, 0o600)
			if b.unreadable {
				os.Chmod(node, 0)
			}
		}
	}
}

// Codex review of #242 round 2, finding 1: the UUID scan fails closed. A
// device it can read, or that udev probed, is judged; one with neither, or
// whose size cannot be read, refuses.
func TestUUIDHoldersFailsClosed(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root opens any node")
	}
	u := []byte{0x3f, 0x1c, 0x2a, 0x9e, 0x44, 0x01, 0x4b, 0x7a, 0x8c, 0x3d, 0x00, 0x11, 0x22, 0x33, 0x44, 0x55}
	ours := superblock(ext4Magic, u)
	other := superblock(ext4Magic, make([]byte, 16))
	base := map[string]blockDev{
		"vda":   {size: "100", rdev: "254:0", sb: ours},
		"vdb":   {size: "100", rdev: "254:16", sb: other},
		"loop0": {size: "0", rdev: "7:0"},                                                            // unbound
		"md0":   {size: "100", rdev: "9:0", udev: "E:ID_FS_TYPE=xfs\n", sb: other, unreadable: true}, // udev only
	}
	d := mountTree(t, fixtureMountinfo)
	blockTree(t, d, base)
	if h, err := d.UUIDHolders(testFSUUID); err != nil || !slices.Equal(h, []string{"254:0"}) {
		t.Fatalf("holders %v %v", h, err)
	}
	for name, c := range map[string]struct {
		dev     blockDev
		holders []string
		code    string
	}{
		"clone readable":          {blockDev{size: "100", rdev: "8:0", sb: ours}, []string{"254:0", "8:0"}, ""},
		"clone in udev only":      {blockDev{size: "100", rdev: "9:1", udev: "E:ID_FS_UUID=" + testFSUUID + "\n", sb: other, unreadable: true}, []string{"254:0", "9:1"}, ""},
		"no udev record, no read": {blockDev{size: "100", rdev: "9:2", sb: other, unreadable: true}, nil, CodeUnavailable},
		"no node, no udev record": {blockDev{size: "100", rdev: "9:3"}, nil, CodeUnavailable},
		"size unreadable":         {blockDev{rdev: "9:4", sb: ours}, nil, CodeUnavailable},
	} {
		d := mountTree(t, fixtureMountinfo)
		devs := maps.Clone(base)
		devs["x"+strings.ReplaceAll(name, " ", "")] = c.dev
		blockTree(t, d, devs)
		h, err := d.UUIDHolders(testFSUUID)
		slices.Sort(h)
		want := slices.Sorted(slices.Values(c.holders))
		if c.code != "" {
			if err == nil || RefusalCode(err) != c.code {
				t.Errorf("%s: %v %v", name, h, err)
			}
		} else if err != nil || !slices.Equal(h, want) {
			t.Errorf("%s: %v %v", name, h, err)
		}
	}
}

func TestMountedAtSandboxDuplicates(t *testing.T) {
	const first = "40 22 8:17 / /mnt/data rw - ext4 /dev/sdb1 rw\n"
	const alias = "51 33 8:17 / /mnt/data rw - ext4 /dev/sdb1 rw\n"
	for _, text := range []string{first + alias, alias + first + alias} {
		st, ok, err := mountTree(t, text).MountedAt("/mnt/data")
		if err != nil || !ok || st != (MountState{ID: "40,51", Rdev: "8:17", Root: "/", FSType: "ext4"}) {
			t.Errorf("sandbox aliases: %+v, %v, %v", st, ok, err)
		}
	}
	for from, to := range map[string]string{"8:17": "8:18", "ext4": "xfs", " / ": " /sub ", "rw -": "ro -"} {
		text := first + alias + strings.Replace(alias, from, to, 1)
		if _, ok, err := mountTree(t, text).MountedAt("/mnt/data"); ok || RefusalCode(err) != CodePolicy {
			t.Errorf("conflicting %q: %v, %v", to, ok, err)
		}
	}
}
