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
