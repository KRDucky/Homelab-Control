// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"homelab-control/backend/internal/aptapply"
	"homelab-control/backend/internal/dockerinstall"
)

func dockerRoot(t *testing.T) (string, []byte) {
	t.Helper()
	root := testRoot(t) // Ubuntu noble: Docker publishes that suite
	key, err := os.ReadFile("../../../packaging/common/keys/docker.asc")
	if err != nil {
		t.Fatal(err)
	}
	put(t, root+dockerinstall.ShippedKeyPath, key)
	return root, key
}

func put(t *testing.T, p string, b []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

var dockerReq = aptapply.Request{Version: aptapply.ProtocolVersion, Action: aptapply.ActionDockerSource}

func TestDockerSourceWritesKeyAndSource(t *testing.T) {
	root, key := dockerRoot(t)
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	res := execute(dockerReq, root, time.Now)
	if !res.OK || res.Changed != 2 {
		t.Fatalf("%+v", res)
	}
	got, _ := os.ReadFile(root + dockerinstall.KeyringPath)
	src, _ := os.ReadFile(root + dockerinstall.SourcesPath)
	if !bytes.Equal(got, key) || !strings.Contains(string(src), "URIs: https://download.docker.com/linux/ubuntu\nSuites: noble\nComponents: stable\n") ||
		!strings.Contains(string(src), "Signed-By: /etc/apt/keyrings/docker.asc\n") {
		t.Fatalf("%s", src)
	}
	if fi, _ := os.Stat(root + dockerinstall.SourcesPath); fi.Mode().Perm() != 0o644 {
		t.Errorf("mode %v", fi.Mode())
	}
	// APT reads the keyring as _apt: a directory created under the unit's UMask 0077 must still be 0755.
	if fi, _ := os.Stat(filepath.Dir(root + dockerinstall.KeyringPath)); fi.Mode().Perm() != 0o755 {
		t.Errorf("keyring dir mode %v", fi.Mode())
	}
	// A second run refuses: docker.sources now exists and is never overwritten.
	if res := execute(dockerReq, root, time.Now); res.OK {
		t.Fatalf("rewrote: %+v", res)
	}
}

func TestDockerSourceReusesMatchingKeyring(t *testing.T) {
	root, key := dockerRoot(t)
	put(t, root+dockerinstall.KeyringPath, key)
	res := execute(dockerReq, root, time.Now)
	if !res.OK || res.Changed != 1 || !strings.Contains(res.Message, "reused") {
		t.Fatalf("%+v", res)
	}
}

// TestDockerSourceRefusals: nothing is written when the shipped key is not
// the pinned key, when a source or keyring exists with other content, on a
// release without a verified Docker suite, or for a request with extra fields.
func TestDockerSourceRefusals(t *testing.T) {
	cases := map[string]func(t *testing.T, root string, key []byte){
		"wrong shipped key": func(t *testing.T, root string, key []byte) {
			put(t, root+dockerinstall.ShippedKeyPath, bytes.Replace(key, []byte("mQINBFit"), []byte("mQINBFiu"), 1))
		},
		"missing shipped key": func(t *testing.T, root string, _ []byte) { os.Remove(root + dockerinstall.ShippedKeyPath) },
		"existing list":       func(t *testing.T, root string, _ []byte) { put(t, root+dockerinstall.ListPath, []byte("deb x y z\n")) },
		"existing sources":    func(t *testing.T, root string, _ []byte) { put(t, root+dockerinstall.SourcesPath, []byte("# mine\n")) },
		"other keyring":       func(t *testing.T, root string, _ []byte) { put(t, root+dockerinstall.KeyringPath, []byte("not a key")) },
		"no docker suite": func(t *testing.T, root string, _ []byte) {
			put(t, root+"/usr/lib/os-release", []byte("ID=debian\nVERSION_CODENAME=forky\n"))
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			root, key := dockerRoot(t)
			setup(t, root, key)
			before, _ := os.ReadFile(root + dockerinstall.KeyringPath)
			res := execute(dockerReq, root, time.Now)
			if res.OK {
				t.Fatalf("accepted: %+v", res)
			}
			after, _ := os.ReadFile(root + dockerinstall.KeyringPath)
			if !bytes.Equal(before, after) {
				t.Error("keyring changed")
			}
			if name != "existing sources" {
				if _, err := os.Stat(root + dockerinstall.SourcesPath); !os.IsNotExist(err) {
					t.Error("docker.sources written")
				}
			}
		})
	}
	root, _ := dockerRoot(t)
	for _, r := range []aptapply.Request{
		{Version: aptapply.ProtocolVersion, Action: aptapply.ActionDockerSource, File: dockerinstall.SourcesPath},
		{Version: aptapply.ProtocolVersion, Action: aptapply.ActionDockerSource, Digest: strings.Repeat("a", 64)},
		{Version: aptapply.ProtocolVersion, Action: aptapply.ActionDockerSource, To: "https://evil.example/"},
	} {
		if res := execute(r, root, time.Now); res.OK {
			t.Errorf("request with extra fields accepted: %+v", r)
		}
	}
}
