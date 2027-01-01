// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"errors"
	"homelab-control/backend/internal/safefile"
	"os"
	"strings"
	"testing"

	"homelab-control/backend/internal/mergerfsapply"
)

func TestPersistWritesBackupAndRefusesForeignMount(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(root+"/etc", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(root+"/etc/fstab", []byte("/dev/sda1 / ext4 defaults 0 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	spec, err := mergerfsapply.Validate(mergerfsapply.Request{
		Action: mergerfsapply.ActionPersist, Mountpoint: "/mnt/pool",
		Branches: []string{"/mnt/disk1", "/mnt/disk2"}, Policy: "mfs",
		Parity:  []string{"/mnt/parity1/snapraid.parity"},
		Content: []string{"/var/snapraid/content", "/mnt/disk1/snapraid.content"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := persist(root, spec); err != nil {
		t.Fatal(err)
	}
	fstab, err := os.ReadFile(root + "/etc/fstab")
	if err != nil || !strings.Contains(string(fstab), "fuse.mergerfs") || !strings.Contains(string(fstab), "/dev/sda1 / ext4") {
		t.Fatalf("fstab: %v %s", err, fstab)
	}
	bak, err := os.ReadFile(root + mergerfsapply.FstabBackup)
	if err != nil || strings.Contains(string(bak), "fuse.mergerfs") {
		t.Fatalf("backup should be the previous file: %v %s", err, bak)
	}
	conf, err := os.ReadFile(root + mergerfsapply.SnapraidPath)
	if err != nil || strings.Contains(string(conf), "include") || !strings.Contains(string(conf), "data d1 /mnt/disk1\n") {
		t.Fatalf("conf: %v %s", err, conf)
	}
	if err := os.WriteFile(root+"/etc/fstab", []byte("/dev/sda1 /mnt/pool ext4 defaults 0 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := persist(root, spec); err == nil {
		t.Fatal("replaced a non-mergerfs fstab line")
	}
}

// A hand-written snapraid.conf (other disk names, excludes, settings) must not
// be replaced: SnapRAID's content file is keyed on the disk names, so a
// rewrite to d1..dN breaks the existing array. Nothing, not even fstab, is
// written in that case. A file this helper wrote is replaced.
func TestPersistRefusesUnmanagedSnapraidConf(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(root+"/etc", 0o755); err != nil {
		t.Fatal(err)
	}
	const fstab0 = "/dev/sda1 / ext4 defaults 0 1\n"
	const conf0 = "parity /mnt/parity/snapraid.parity\ncontent /var/snapraid.content\ndata media /mnt/disk1/\nexclude *.tmp\n"
	if err := os.WriteFile(root+"/etc/fstab", []byte(fstab0), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(root+mergerfsapply.SnapraidPath, []byte(conf0), 0o644); err != nil {
		t.Fatal(err)
	}
	spec, err := mergerfsapply.Validate(mergerfsapply.Request{
		Action: mergerfsapply.ActionPersist, Mountpoint: "/mnt/pool",
		Branches: []string{"/mnt/disk1", "/mnt/disk2"}, Policy: "mfs",
		Parity:  []string{"/mnt/parity1/snapraid.parity"},
		Content: []string{"/var/snapraid/content", "/mnt/disk1/snapraid.content"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := persist(root, spec); err == nil {
		t.Fatal("replaced a hand-written snapraid.conf")
	}
	if b, _ := os.ReadFile(root + mergerfsapply.SnapraidPath); string(b) != conf0 {
		t.Fatalf("snapraid.conf changed: %s", b)
	}
	if b, _ := os.ReadFile(root + "/etc/fstab"); string(b) != fstab0 {
		t.Fatalf("fstab changed: %s", b)
	}
	res, _ := execute(t.Context(), mergerfsapply.Request{Version: 1, Action: mergerfsapply.ActionPersist, Mountpoint: spec.Mountpoint,
		Branches: spec.Branches, Policy: spec.Policy, Parity: spec.Parity, Content: spec.Content}, root)
	if res.OK || !strings.Contains(res.Summary, "not written by Homelab Control") {
		t.Fatalf("%+v", res)
	}

	managed, err := spec.SnapraidConf()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(root+mergerfsapply.SnapraidPath, []byte(managed), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := persist(root, spec); err != nil {
		t.Fatalf("a file this helper wrote must be replaceable: %v", err)
	}
}

func TestSummaryOmitsPaths(t *testing.T) {
	res := done(true, 0, "wrote /mnt/pool", "")
	if res.OK || strings.Contains(res.Summary, "/") {
		t.Fatalf("%+v", res)
	}
}

// Review finding on #181: status text cut at MaxStatusOutput must be marked,
// so the broker does not present the prefix as a complete report.
func TestStatusResultMarksCutOutput(t *testing.T) {
	res := statusResult(-1, []byte("SnapRAID status report:\n"), true)
	if res.OK || !res.OutputTruncated || res.Output == "" {
		t.Fatalf("%+v", res)
	}
	res = statusResult(0, []byte("No error detected.\n"), false)
	if !res.OK || res.OutputTruncated || res.Output != "No error detected.\n" {
		t.Fatalf("%+v", res)
	}
}

// Codex review of #240, findings 3 and 5 (the other /etc/fstab writer): a
// restrictive table keeps its mode, and the backup is root only.
func TestPersistKeepsARestrictiveFstab(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(root+"/etc", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(root+"/etc/fstab", []byte("/dev/sda1 / ext4 defaults 0 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	spec, err := mergerfsapply.Validate(mergerfsapply.Request{
		Action: mergerfsapply.ActionPersist, Mountpoint: "/mnt/pool",
		Branches: []string{"/mnt/disk1", "/mnt/disk2"}, Policy: "mfs",
		Parity:  []string{"/mnt/parity1/snapraid.parity"},
		Content: []string{"/var/snapraid/content", "/mnt/disk1/snapraid.content"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := persist(root, spec); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{root + "/etc/fstab", root + mergerfsapply.FstabBackup} {
		if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v %v", p, err, fi)
		}
	}
}

// Codex review of #240 round 2, finding 4: when snapraid.conf cannot be
// written, the fstab change is undone only while the table still holds it.
// A table the helper created is removed; one another writer has changed
// since (here the storage helper adding its line) is kept, and the error
// says the line may remain.
func TestPersistRollbackKeepsAnotherWritersLine(t *testing.T) {
	spec, err := mergerfsapply.Validate(mergerfsapply.Request{
		Action: mergerfsapply.ActionPersist, Mountpoint: "/mnt/pool",
		Branches: []string{"/mnt/disk1", "/mnt/disk2"}, Policy: "mfs",
		Parity:  []string{"/mnt/parity1/snapraid.parity"},
		Content: []string{"/var/snapraid/content", "/mnt/disk1/snapraid.content"},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { writeSnapraid = safefile.Replace })
	for _, interleave := range []bool{false, true} {
		root := t.TempDir()
		if err := os.MkdirAll(root+"/etc", 0o755); err != nil {
			t.Fatal(err)
		}
		fstab := root + "/etc/fstab"
		other := "UUID=3f1c2a9e-4401-4b7a-8c3d-001122334455 /mnt/data ext4 defaults,nofail,x-homelab-control 0 2\n"
		writeSnapraid = func(string, string, []byte, []byte, int64) error {
			if interleave {
				b, _ := os.ReadFile(fstab)
				if err := safefile.Replace(fstab, "", b, append(b, other...), 1<<20); err != nil {
					t.Fatal(err)
				}
			}
			return errors.New("disk full")
		}
		err := persist(root, spec)
		b, rerr := os.ReadFile(fstab)
		switch {
		case !interleave && (err == nil || !os.IsNotExist(rerr)):
			t.Errorf("created table not removed: %v %v %q", err, rerr, b)
		case interleave && (err == nil || !strings.Contains(err.Error(), "could not be restored") || !strings.Contains(string(b), other)):
			t.Errorf("another writer's line lost: %v %q", err, b)
		}
	}
}

// A new table that is in place but could not be flushed is undone, and
// snapraid.conf is not written.
func TestPersistUndoesAnUnflushedFstab(t *testing.T) {
	spec, err := mergerfsapply.Validate(mergerfsapply.Request{
		Action: mergerfsapply.ActionPersist, Mountpoint: "/mnt/pool",
		Branches: []string{"/mnt/disk1", "/mnt/disk2"}, Policy: "mfs",
		Parity:  []string{"/mnt/parity1/snapraid.parity"},
		Content: []string{"/var/snapraid/content", "/mnt/disk1/snapraid.content"},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { replaceFstab = safefile.Replace })
	replaceFstab = func(path, backup string, expected, data []byte, max int64) error {
		if err := safefile.Replace(path, backup, expected, data, max); err != nil {
			return err
		}
		return safefile.ErrUnsynced
	}
	root := t.TempDir()
	const before = "UUID=3f1c2a9e-4401-4b7a-8c3d-001122334455 / ext4 defaults 0 1\n"
	if err := os.MkdirAll(root+"/etc", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(root+"/etc/fstab", []byte(before), 0o644); err != nil {
		t.Fatal(err)
	}
	err = persist(root, spec)
	b, _ := os.ReadFile(root + "/etc/fstab")
	if !errors.Is(err, safefile.ErrUnsynced) || string(b) != before {
		t.Errorf("%v %q", err, b)
	}
	// The person is told what a failed undo leaves behind.
	replaceFstab = func(path, backup string, expected, data []byte, max int64) error {
		if err := safefile.Replace(path, backup, expected, data, max); err != nil {
			return err
		}
		if err := os.WriteFile(path, append(data, "# edited\n"...), 0o644); err != nil {
			t.Fatal(err)
		}
		return safefile.ErrUnsynced
	}
	res, _ := execute(context.Background(), mergerfsapply.Request{
		Action: mergerfsapply.ActionPersist, Mountpoint: "/mnt/pool",
		Branches: []string{"/mnt/disk1", "/mnt/disk2"}, Policy: "mfs",
		Parity:  []string{"/mnt/parity1/snapraid.parity"},
		Content: []string{"/var/snapraid/content", "/mnt/disk1/snapraid.content"},
	}, root)
	if j, _ := json.Marshal(res); res.OK || !strings.Contains(string(j), "new line may remain and mount at boot") {
		t.Errorf("%s", j)
	}
	if _, err := os.Stat(root + mergerfsapply.SnapraidPath); !os.IsNotExist(err) {
		t.Errorf("snapraid.conf was written: %v", err)
	}
}

func persistRequest() mergerfsapply.Request {
	return mergerfsapply.Request{
		Version: 1, Action: mergerfsapply.ActionPersist, Mountpoint: "/mnt/pool",
		Branches: []string{"/mnt/a", "/mnt/b"}, Policy: "mfs",
		Parity: []string{"/mnt/p/parity"}, Content: []string{"/var/snapraid/content", "/mnt/a/content"},
	}
}

func TestPersistSnapraidSnapshot(t *testing.T) {
	const managed = mergerfsapply.SnapraidManagedHeader + "\n# prior\n"
	const original = "# administrator mounts\n"
	const backup = "previous backup"
	for _, tc := range []struct {
		name          string
		before, after []byte // nil means absent
		conflict      bool
	}{
		{"create", nil, nil, false},
		{"update", []byte(managed), []byte(managed), false},
		{"empty", []byte{}, []byte{}, false},
		{"foreign creation", nil, []byte("data photos /mnt/photos/\n"), true},
		{"empty creation", nil, []byte{}, true},
		{"empty removed", []byte{}, nil, true},
		{"edited", []byte(managed), []byte(managed + "exclude *.tmp\n"), true},
		{"removed", []byte(managed), nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.Mkdir(root+"/etc", 0700); err != nil {
				t.Fatal(err)
			}
			tab, snap, bak := root+mergerfsapply.FstabPath, root+mergerfsapply.SnapraidPath, root+mergerfsapply.SnapraidBak
			put := func(path string, data []byte) {
				t.Helper()
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			check := func(path string, want []byte, mode os.FileMode) {
				t.Helper()
				got, err := os.ReadFile(path)
				if want == nil && os.IsNotExist(err) {
					return
				}
				if err != nil || want == nil || string(got) != string(want) {
					t.Fatalf("%s: got %q (%v), want %q", path, got, err, want)
				}
				if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != mode {
					t.Fatalf("%s: %v %v, want %o", path, fi, err, mode)
				}
			}
			put(tab, []byte(original))
			put(bak, []byte(backup))
			if tc.before != nil {
				put(snap, tc.before)
			}
			if tc.conflict {
				t.Cleanup(func() { replaceFstab = safefile.Replace })
				replaceFstab = func(path, backup string, expected, data []byte, max int64) error {
					if err := safefile.Replace(path, backup, expected, data, max); err != nil {
						return err
					}
					if tc.after != nil {
						put(snap, tc.after)
					} else if err := os.Remove(snap); err != nil {
						t.Fatal(err)
					}
					return nil
				}
				res, _ := execute(t.Context(), persistRequest(), root)
				if res.OK || !strings.Contains(res.Summary, "snapraid.conf changed") {
					t.Fatalf("%+v", res)
				}
				check(tab, []byte(original), 0600)
				check(snap, tc.after, 0600)
				check(bak, []byte(backup), 0600)
				// An administrator restores a managed definition before a fresh save.
				replaceFstab = safefile.Replace
				put(snap, []byte(managed))
				tc.before = []byte(managed)
			}
			res, _ := execute(t.Context(), persistRequest(), root)
			if !res.OK {
				t.Fatalf("%+v", res)
			}
			spec, err := mergerfsapply.Validate(persistRequest())
			if err != nil {
				t.Fatal(err)
			}
			conf, err := spec.SnapraidConf()
			if err != nil {
				t.Fatal(err)
			}
			if tc.before == nil {
				check(snap, []byte(conf), 0644)
				check(bak, []byte(backup), 0600)
			} else {
				check(snap, []byte(conf), 0600)
				check(bak, tc.before, 0600)
			}
		})
	}
}

func TestPersistSnapraidFlushFailure(t *testing.T) {
	t.Cleanup(func() { writeSnapraid = safefile.Replace })
	for _, edit := range []bool{false, true} {
		root := t.TempDir()
		tab := root + mergerfsapply.FstabPath
		const original = "# prior\n"
		if err := os.Mkdir(root+"/etc", 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(tab, []byte(original), 0600); err != nil {
			t.Fatal(err)
		}
		want := original
		writeSnapraid = func(path, backup string, expected, data []byte, max int64) error {
			if err := safefile.Replace(path, backup, expected, data, max); err != nil {
				return err
			}
			if edit {
				b, err := os.ReadFile(tab)
				if err != nil {
					t.Fatal(err)
				}
				want = string(b) + "# later\n"
				if err := safefile.Replace(tab, "", b, []byte(want), max); err != nil {
					t.Fatal(err)
				}
			}
			return safefile.ErrUnsynced
		}
		res, _ := execute(t.Context(), persistRequest(), root)
		if res.OK || !strings.Contains(res.Summary, "snapraid.conf was replaced but could not be flushed") ||
			strings.Contains(res.Summary, "new line may remain") != edit ||
			strings.Contains(res.Summary, "fstab change was undone") == edit || len(res.Summary) > 200 || containsPath(res.Summary) {
			t.Fatalf("%+v", res)
		}
		if b, err := os.ReadFile(tab); err != nil || string(b) != want {
			t.Fatalf("fstab %q %v", b, err)
		}
		if b, err := os.ReadFile(root + mergerfsapply.SnapraidPath); err != nil || !strings.Contains(string(b), "data d1 /mnt/a") {
			t.Fatalf("snapraid.conf %q %v", b, err)
		}
	}
}
