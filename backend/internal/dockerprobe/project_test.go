// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package dockerprobe

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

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
	files, err := HashProjectFiles(root, []string{"compose.yaml"}, AnyOwner)
	if err != nil || len(files) != 2 || files[1].Path != ".env" || files[1].Exists || files[0].SHA256 != composeinfo.Hash([]byte("services: {}\n")) {
		t.Fatalf("%+v %v", files, err)
	}
	os.Symlink("/etc/hostname", filepath.Join(dir, ".env"))
	if _, err := HashProjectFiles(root, []string{"compose.yaml"}, AnyOwner); err == nil {
		t.Fatal("symlinked .env hashed")
	}
	if _, err := HashProjectFiles(root, []string{"missing.yaml"}, AnyOwner); err == nil {
		t.Fatal("missing compose file accepted")
	}
}

func TestMarkAdoptionsAndRecordChecks(t *testing.T) {
	root := t.TempDir()
	p := &Probe{Root: root, SocketUID: os.Getuid()}
	system := dockerinfo.EndpointConfig{ID: "system", Mode: dockerinfo.ModeRootful}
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
	p.markAdoptions(system, ps)
	if ps[0].Adopted || !ps[0].AdoptionRequired {
		t.Fatalf("%+v", ps[0])
	}
	store := filepath.Join(root, composeinfo.AdoptionPath)
	os.MkdirAll(filepath.Dir(store), 0o711)
	rec := `{"version":1,"projects":[{"endpoint":"system","project":"media","workingDir":"/opt/dockhand/media","ownerAtAdoption":"dockhand","files":[{"path":"compose.yaml","sha256":"` +
		composeinfo.Hash([]byte(body)) + `"},{"path":".env","sha256":""}],"adoptedAt":"2026-12-18T00:00:00Z","adoptedBy":"alice"}]}`
	os.WriteFile(store, []byte(rec), 0o600)
	ps = project()
	p.markAdoptions(system, ps)
	if !ps[0].Adopted || ps[0].AdoptionChanged || ps[0].AdoptionRequired {
		t.Fatalf("adopted: %+v", ps[0])
	}
	// HC-013: on a rootless endpoint the recorded directory must still belong
	// to the endpoint's user, or the root probe does not read it.
	ps = project()
	p.markAdoptions(dockerinfo.EndpointConfig{ID: "system", Mode: dockerinfo.ModeRootless, UID: os.Getuid() + 1}, ps)
	if !ps[0].Adopted || !ps[0].AdoptionChanged || !ps[0].AdoptionRequired {
		t.Fatalf("another user's directory hashed: %+v", ps[0])
	}
	// Another endpoint's project of the same name is not adopted.
	ps = project()
	p.markAdoptions(dockerinfo.EndpointConfig{ID: "alice", Mode: dockerinfo.ModeRootless, UID: os.Getuid()}, ps)
	if ps[0].Adopted {
		t.Fatal("record applied to another endpoint")
	}
	os.WriteFile(filepath.Join(dir, ".env"), []byte("A=1\n"), 0o600)
	ps = project()
	p.markAdoptions(system, ps)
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

// HC-013: project files are checked on the open descriptor: a FIFO is
// refused without blocking, and on a rootless endpoint a file of another
// user (a hard link, say) is not read.
func TestOpenProjectFileChecksTheOpenFile(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("services: {}\n"), 0o644)
	if err := syscall.Mkfifo(filepath.Join(dir, ".env"), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	done := make(chan error, 1)
	go func() { _, err := HashProjectFiles(root, []string{"compose.yaml"}, AnyOwner); done <- err }()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Fatalf("FIFO .env: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("hashing blocked on a FIFO")
	}
	os.Remove(filepath.Join(dir, ".env"))
	if _, err := HashProjectFiles(root, []string{"compose.yaml"}, os.Getuid()); err != nil {
		t.Fatalf("own file refused: %v", err)
	}
	if _, err := HashProjectFiles(root, []string{"compose.yaml"}, os.Getuid()+1); err == nil || !strings.Contains(err.Error(), ErrNotOwned.Error()) {
		t.Fatalf("another user's file hashed: %v", err)
	}
	if _, _, err := OpenProjectFile(root, "compose.yaml", os.Getuid()+1); !errors.Is(err, ErrNotOwned) {
		t.Fatalf("OpenProjectFile: %v", err)
	}
}
