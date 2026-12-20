// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package dockerprobe

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"homelab-control/backend/internal/composeinfo"
	"homelab-control/backend/internal/dockerinfo"
)

// Labelled fixtures, not captured from a host.

func TestRelConfigFiles(t *testing.T) {
	got, err := RelConfigFiles("/opt/app", "/opt/app/compose.yaml,/opt/app/override/extra.yml,/opt/app/compose.yaml")
	if err != nil || strings.Join(got, ",") != "compose.yaml,override/extra.yml" {
		t.Fatalf("%v %v", got, err)
	}
	for _, bad := range []string{"", "/etc/compose.yaml", "/opt/app/../x.yaml", "compose.yaml", "/opt/app"} {
		if _, err := RelConfigFiles("/opt/app", bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestHashProjectFilesRefusesSymlinks(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("services: {}\n"), 0o644)
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	files, err := HashProjectFiles(root, []string{"compose.yaml"})
	if err != nil || len(files) != 2 || files[1].Path != ".env" || files[1].Exists || files[0].SHA256 != composeinfo.Hash([]byte("services: {}\n")) {
		t.Fatalf("%+v %v", files, err)
	}
	os.Symlink("/etc/hostname", filepath.Join(dir, ".env"))
	if _, err := HashProjectFiles(root, []string{"compose.yaml"}); err == nil {
		t.Fatal("symlinked .env hashed")
	}
	if _, err := HashProjectFiles(root, []string{"missing.yaml"}); err == nil {
		t.Fatal("missing compose file accepted")
	}
}

func TestMarkAdoptionsAndRecordChecks(t *testing.T) {
	root := t.TempDir()
	p := &Probe{Root: root, SocketUID: os.Getuid()}
	dir := filepath.Join(root, "opt/dockhand/media")
	os.MkdirAll(dir, 0o755)
	body := "services:\n  app:\n    image: busybox\n"
	os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte(body), 0o644)
	project := func() []dockerinfo.Project {
		return []dockerinfo.Project{{Name: "media", Owner: dockerinfo.OwnerDockhand, WorkingDir: "/opt/dockhand/media",
			ConfigFiles: []string{"/opt/dockhand/media/compose.yaml"}, AdoptionRequired: true}}
	}
	// No record: unchanged.
	ps := project()
	p.markAdoptions("system", ps)
	if ps[0].Adopted || !ps[0].AdoptionRequired {
		t.Fatalf("%+v", ps[0])
	}
	store := filepath.Join(root, composeinfo.AdoptionPath)
	os.MkdirAll(filepath.Dir(store), 0o711)
	rec := `{"version":1,"projects":[{"endpoint":"system","project":"media","workingDir":"/opt/dockhand/media","ownerAtAdoption":"dockhand","files":[{"path":"compose.yaml","sha256":"` +
		composeinfo.Hash([]byte(body)) + `"},{"path":".env","sha256":""}],"adoptedAt":"2026-12-18T00:00:00Z","adoptedBy":"alice"}]}`
	os.WriteFile(store, []byte(rec), 0o600)
	ps = project()
	p.markAdoptions("system", ps)
	if !ps[0].Adopted || ps[0].AdoptionChanged || ps[0].AdoptionRequired {
		t.Fatalf("adopted: %+v", ps[0])
	}
	// Another endpoint's project of the same name is not adopted.
	ps = project()
	p.markAdoptions("alice", ps)
	if ps[0].Adopted {
		t.Fatal("record applied to another endpoint")
	}
	os.WriteFile(filepath.Join(dir, ".env"), []byte("A=1\n"), 0o600)
	ps = project()
	p.markAdoptions("system", ps)
	if !ps[0].Adopted || !ps[0].AdoptionChanged || !ps[0].AdoptionRequired {
		t.Fatalf("changed: %+v", ps[0])
	}
	// A group-writable record is not trusted.
	os.Chmod(store, 0o620)
	if _, err := p.LoadAdoptions(); err == nil {
		t.Fatal("group-writable record loaded")
	}
	os.Chmod(store, 0o600)
	other := &Probe{Root: root, SocketUID: os.Getuid() + 1}
	if _, err := other.LoadAdoptions(); err == nil {
		t.Fatal("record owned by another user loaded")
	}
}
