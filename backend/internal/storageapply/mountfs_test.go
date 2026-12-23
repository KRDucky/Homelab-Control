// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package storageapply

import (
	"os"
	"path/filepath"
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
	if st, ok, err := d.MountedAt("/srv/busy"); err != nil || !ok || st != (MountState{"8:17", "ext4", false}) {
		t.Errorf("%+v %v %v", st, ok, err)
	}
	if st, ok, _ := d.MountedAt("/mnt/my disk"); !ok || st != (MountState{"8:33", "ext4", true}) {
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
