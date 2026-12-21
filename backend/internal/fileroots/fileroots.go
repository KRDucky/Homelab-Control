// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

// Package fileroots loads the administrator's confined-root allow-list. It
// links the standard library only, because the root helper hc-files-perms
// uses it (ADR 0006: no third-party module in a root process); the file
// manager in package filesinfo builds on it.
package fileroots

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"unicode/utf8"
)

// DefaultPath is the administrator's confined-root allow-list.
const DefaultPath = "/etc/homelab-control/files.json"

const maxFile = 16 << 10
const maxRoots = 32

// ErrUnsafe marks a setting file with unsafe ownership or permissions.
var ErrUnsafe = errors.New("file-roots setting is not root-owned or is group/world-writable")

// Root is one allow-listed jail. Path is the canonical host directory; it is
// never returned by the API.
type Root struct {
	ID    string
	Label string
	Path  string
}

// PublicRoot is what the API may return: identifiers only, never host paths.
type PublicRoot struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// Set is the effective allow-list. The zero value has no roots (fail closed).
type Set struct {
	roots []Root
	// Reason explains a fail-closed state ("" when at least one root is usable).
	Reason string
}

// BrowseAvailable is true when the allow-list was readable and has at least
// one valid root.
func (s Set) BrowseAvailable() bool { return len(s.roots) > 0 }

// PublicRoots returns id and label only.
func (s Set) PublicRoots() []PublicRoot {
	out := make([]PublicRoot, len(s.roots))
	for i, r := range s.roots {
		out[i] = PublicRoot{ID: r.ID, Label: r.Label}
	}
	return out
}

type file struct {
	Version int        `json:"version"`
	Roots   []fileRoot `json:"roots"`
}

type fileRoot struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Path  string `json:"path"`
}

var idRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// Load reads the setting. A missing file, empty roots, unreadable file,
// unsafe mode, or any invalid root is an error; callers then fail closed.
func Load(path string, requireRoot bool) (Set, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return Set{}, fmt.Errorf("%s: missing", path)
	}
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return Set{}, fmt.Errorf("%s: refusing to follow a symlink", path)
		}
		return Set{}, fmt.Errorf("%s: %w", path, err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return Set{}, err
	}
	if !fi.Mode().IsRegular() {
		return Set{}, fmt.Errorf("%s: not a regular file", path)
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return Set{}, fmt.Errorf("%s: %w", path, ErrUnsafe)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && requireRoot && st.Uid != 0 {
		return Set{}, fmt.Errorf("%s: %w", path, ErrUnsafe)
	}
	b, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	if err != nil {
		return Set{}, err
	}
	if len(b) > maxFile {
		return Set{}, fmt.Errorf("%s: larger than %d bytes", path, maxFile)
	}
	return Parse(b)
}

// Parse strictly decodes {"version":1,"roots":[{"id","label","path"},...]}.
func Parse(b []byte) (Set, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var f file
	if err := dec.Decode(&f); err != nil {
		return Set{}, fmt.Errorf("file-roots setting: %w", err)
	}
	// More() is the array/object iterator and does not reject a second
	// top-level JSON value. A second Decode must be io.EOF.
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return Set{}, errors.New("file-roots setting: trailing data")
	}
	if f.Version != 1 {
		return Set{}, fmt.Errorf("file-roots setting: unsupported version %d", f.Version)
	}
	if len(f.Roots) == 0 {
		return Set{}, errors.New("file-roots setting: no roots")
	}
	if len(f.Roots) > maxRoots {
		return Set{}, fmt.Errorf("file-roots setting: more than %d roots", maxRoots)
	}
	seen := map[string]bool{}
	var roots []Root
	for _, r := range f.Roots {
		if !idRE.MatchString(r.ID) {
			return Set{}, fmt.Errorf("file-roots setting: invalid root id %q", r.ID)
		}
		if seen[r.ID] {
			return Set{}, fmt.Errorf("file-roots setting: duplicate root id %q", r.ID)
		}
		seen[r.ID] = true
		if err := validLabel(r.Label); err != nil {
			return Set{}, err
		}
		resolved, err := canonicalizeRoot(r.Path)
		if err != nil {
			return Set{}, err
		}
		roots = append(roots, Root{ID: r.ID, Label: r.Label, Path: resolved})
	}
	return Set{roots: roots}, nil
}

func validLabel(s string) error {
	if s == "" || len(s) > 64 {
		return errors.New("file-roots setting: label must be 1 to 64 characters")
	}
	if !utf8.ValidString(s) {
		return errors.New("file-roots setting: label is not valid UTF-8")
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return errors.New("file-roots setting: label must not contain control characters")
		}
	}
	return nil
}

// LoadOrFailClosed never returns an error: a missing, empty, unreadable or
// unsafe setting has no roots.
func LoadOrFailClosed(path string, requireRoot bool) Set {
	s, err := Load(path, requireRoot)
	if err != nil {
		return Set{Reason: "The file-roots setting " + path + " could not be used (" + err.Error() + "), so browsing is disabled."}
	}
	return s
}

func canonicalizeRoot(p string) (string, error) {
	if p == "" || !filepath.IsAbs(p) {
		return "", fmt.Errorf("file-roots setting: path %q is not absolute", p)
	}
	if strings.Contains(p, "\x00") {
		return "", errors.New("file-roots setting: path contains NUL")
	}
	trimmed := strings.TrimSuffix(p, string(filepath.Separator))
	if trimmed == "" {
		trimmed = p
	}
	cleaned := filepath.Clean(p)
	if cleaned != p && cleaned != trimmed {
		return "", fmt.Errorf("file-roots setting: path %q is not canonical", p)
	}
	resolved, err := filepath.EvalSymlinks(cleaned)
	if err != nil {
		return "", fmt.Errorf("file-roots setting: path %q could not be canonicalized: %w", cleaned, err)
	}
	if !filepath.IsAbs(resolved) {
		return "", fmt.Errorf("file-roots setting: path %q resolved to a relative location", p)
	}
	if forbiddenPath(resolved) {
		return "", fmt.Errorf("file-roots setting: path %q is not an allowed root", cleaned)
	}
	f, err := os.OpenFile(resolved, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY, 0)
	if err != nil {
		return "", fmt.Errorf("file-roots setting: path %q is not a confined directory: %w", resolved, err)
	}
	defer f.Close()
	return resolved, nil
}

func forbiddenPath(p string) bool {
	if p == "/" {
		return true
	}
	for _, prefix := range []string{"/etc", "/root", "/proc", "/sys", "/home"} {
		if p == prefix || strings.HasPrefix(p, prefix+"/") {
			return true
		}
	}
	return false
}

// Resolve returns the allow-listed root with this id, including its host
// path. Only privileged helpers that must re-resolve a {root, path}
// selection use it (hc-files-perms); the API never returns Root.Path.
func (s Set) Resolve(id string) (Root, bool) {
	for _, r := range s.roots {
		if r.ID == id {
			return r, true
		}
	}
	return Root{}, false
}
