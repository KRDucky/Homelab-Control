// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package storageapply

import (
	"os"
	"path/filepath"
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
	return Disks{Root: root}
}

const fixtureMountinfo = `22 1 254:1 / / rw,relatime shared:1 - ext4 /dev/vda1 rw
40 22 8:17 / /srv/busy rw,relatime shared:9 - ext4 /dev/sdb1 rw
41 22 8:33 / /mnt/my\040disk rw,relatime shared:10 - ext4 /dev/sdc1 rw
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
	if r, ok, err := d.MountedAt("/srv/busy"); err != nil || !ok || r != "8:17" {
		t.Errorf("%q %v %v", r, ok, err)
	}
	if r, ok, _ := d.MountedAt("/mnt/my disk"); !ok || r != "8:33" {
		t.Errorf("escaped path: %q %v", r, ok)
	}
	if _, ok, _ := d.MountedAt("/mnt/none"); ok {
		t.Error("found a mount that is not there")
	}
}

func TestWriteFstabKeepsABackup(t *testing.T) {
	d := mountTree(t, fixtureMountinfo)
	if got, err := d.ReadFstab(); err != nil || got != "" {
		t.Fatalf("missing table: %q %v", got, err)
	}
	if err := d.WriteFstab("a / ext4 defaults 0 1\n"); err != nil {
		t.Fatal(err)
	}
	if err := d.WriteFstab("b / ext4 defaults 0 1\n"); err != nil {
		t.Fatal(err)
	}
	cur, _ := os.ReadFile(filepath.Join(d.Root, FstabPath))
	bak, _ := os.ReadFile(filepath.Join(d.Root, FstabBackup))
	fi, _ := os.Stat(filepath.Join(d.Root, FstabPath))
	if string(cur) != "b / ext4 defaults 0 1\n" || string(bak) != "a / ext4 defaults 0 1\n" || fi.Mode().Perm() != 0o644 {
		t.Errorf("table %q backup %q mode %v", cur, bak, fi.Mode())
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
