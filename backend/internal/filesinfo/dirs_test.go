// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package filesinfo

import (
	"os"
	"path/filepath"
	"testing"
)

func TestListDirsDirectoriesOnlyNoSymlinks(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	for _, d := range []string{"root/media/tv", "root/empty", "outside/secret"} {
		if err := os.MkdirAll(filepath.Join(base, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "file.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(base, "outside"), filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}
	set, err := Parse([]byte(`{"version":1,"roots":[{"id":"data","label":"Data","path":"` + root + `"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	l, err := set.ListDirs("data", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Entries) != 2 || l.Entries[0].Name != "empty" || l.Entries[1].Name != "media" {
		t.Fatalf("entries: %+v", l.Entries)
	}
	if l.Entries[0].Empty == nil || !*l.Entries[0].Empty || l.Entries[1].Empty == nil || *l.Entries[1].Empty {
		t.Fatalf("empty flags: %+v", l.Entries)
	}
	if l.Entries[1].Device != l.Self.Device || l.Self.FreeBytes == nil || l.Entries[1].Mode != "0755" {
		t.Fatalf("metadata: %+v / %+v", l.Self, l.Entries[1])
	}
	if _, err := set.ListDirs("data", "escape"); err == nil {
		t.Fatal("listed through a symlink")
	}
	if _, err := set.ListDirs("data", "../outside"); err == nil {
		t.Fatal("escaped the root")
	}
	if _, err := set.ListDirs("data", "file.txt"); err == nil {
		t.Fatal("listed a file")
	}
}
