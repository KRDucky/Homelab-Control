// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package fileroots

import (
	"encoding/json"
	"go/build"
	"strings"
	"testing"
)

func setting(t *testing.T, roots ...fileRoot) []byte {
	t.Helper()
	b, err := json.Marshal(file{Version: 1, Roots: roots})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestParseAndResolve(t *testing.T) {
	dir := t.TempDir()
	s, err := Parse(setting(t, fileRoot{ID: "lab", Label: "Lab", Path: dir}))
	if err != nil || !s.BrowseAvailable() {
		t.Fatalf("valid setting: %v", err)
	}
	if r, ok := s.Resolve("lab"); !ok || r.Path == "" || r.Label != "Lab" {
		t.Fatalf("Resolve(lab) = %+v, %v", r, ok)
	}
	if _, ok := s.Resolve("other"); ok {
		t.Fatal("unknown root resolved")
	}
	if p := s.PublicRoots(); len(p) != 1 || p[0].ID != "lab" {
		t.Fatalf("public roots %+v", p)
	}
	for name, b := range map[string][]byte{
		"bad id":    setting(t, fileRoot{ID: "Lab!", Label: "Lab", Path: dir}),
		"etc":       setting(t, fileRoot{ID: "etc", Label: "Etc", Path: "/etc"}),
		"relative":  setting(t, fileRoot{ID: "rel", Label: "Rel", Path: "srv"}),
		"duplicate": setting(t, fileRoot{ID: "lab", Label: "A", Path: dir}, fileRoot{ID: "lab", Label: "B", Path: dir}),
		"no roots":  setting(t),
	} {
		if _, err := Parse(b); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	var zero Set
	if zero.BrowseAvailable() {
		t.Fatal("zero Set has roots")
	}
	if s := LoadOrFailClosed(dir+"/missing.json", false); s.BrowseAvailable() || s.Reason == "" {
		t.Fatalf("missing setting not fail-closed: %+v", s)
	}
}

// The root helper hc-files-perms imports this package, so it must stay on the
// standard library (ADR 0006; scripts/check-go-deps.py checks the binary).
func TestStandardLibraryOnly(t *testing.T) {
	pkg, err := build.ImportDir(".", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, imp := range pkg.Imports {
		if first := strings.SplitN(imp, "/", 2)[0]; strings.Contains(first, ".") {
			t.Errorf("imports third-party package %s", imp)
		}
	}
}
