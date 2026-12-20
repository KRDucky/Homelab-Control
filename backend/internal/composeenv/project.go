// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package composeenv

import (
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"slices"
	"strings"
	"syscall"

	"go.yaml.in/yaml/v4"

	"homelab-control/backend/internal/composeinfo"
)

const (
	MaxFiles = 1024
	MaxDepth = 12
	MaxTotal = 4 << 20
)

type Options struct {
	ComposeFiles, EnvFiles, Candidates, Profiles []string
	Shell                                        map[string]string
	Images                                       map[string]map[string]string
	SecretKeys                                   map[string]bool
	SecretPatterns                               []string
	Proposed                                     map[string]Document
	Reveal                                       bool
}

type File struct {
	Path                                  string
	Template, Interpolation, Service, Raw bool
}
type Result struct {
	Valid         bool
	Files         []File
	Interpolation Values
	Services      map[string]Values
	References    []Reference
	Findings      []Finding
}

type analysis struct {
	Result
	opts                                                                  Options
	unsafeKey                                                             map[*yaml.Node]bool
	root                                                                  *os.Root
	files                                                                 map[string]File
	used, stack                                                           map[string]bool
	materialized, remaining, readLeft, visited, reads, nodes, definitions int
	stopped                                                               bool
}

func safe(p string) bool {
	return composeinfo.ValidRelFile(p) && fs.ValidPath(p) && p != "." && !strings.ContainsAny(p, "\\:\r\n\x00") && strings.Count(p, "/") < MaxDepth
}

func (a *analysis) scan(dir string, depth int) {
	if depth > MaxDepth {
		a.limit()
		return
	}
	f, err := a.root.Open(dir)
	if err != nil {
		a.issue("error", "directory-unreadable", dir, "", 0)
		return
	}
	defer f.Close()
	entries, err := f.ReadDir(MaxFiles + 1 - a.visited)
	if err != nil && err != io.EOF {
		a.issue("error", "directory-unreadable", dir, "", 0)
		return
	}
	a.visited += len(entries)
	if a.visited > MaxFiles {
		a.limit()
		return
	}
	slices.SortFunc(entries, func(x, y os.DirEntry) int { return strings.Compare(x.Name(), y.Name()) })
	for _, e := range entries {
		if a.stopped {
			return
		}
		name := e.Name()
		p := path.Join(dir, name)
		if e.Type()&os.ModeSymlink != 0 {
			a.issue("info", "symlink-skipped", p, "", 0)
			continue
		}
		if e.IsDir() {
			if name != ".git" {
				a.scan(p, depth+1)
			}
			continue
		}
		if !e.Type().IsRegular() {
			continue
		}
		if name == ".env" || strings.HasPrefix(name, ".env.") || strings.HasSuffix(name, ".env") || strings.Contains(name, ".env.") || slices.Contains(a.opts.Candidates, p) {
			a.files[p] = File{Path: p, Template: strings.HasSuffix(name, ".example") || strings.HasSuffix(name, ".sample") || strings.HasSuffix(name, ".template")}
		}
	}
}

// Only the caller authorizes the root. Inputs cannot change it.
func (a *analysis) read(p string, optional bool) (string, bool) {
	if a.stopped {
		return "", false
	}
	a.reads++
	if a.reads > 256 {
		a.limit()
		return "", false
	}
	if !safe(p) || strings.Contains("/"+p+"/", "/.git/") {
		a.issue("error", "external-input", "", "", 0)
		return "", false
	}
	if proposed, ok := a.opts.Proposed[p]; ok {
		a.readLeft -= len(proposed.text)
		if a.readLeft < 0 {
			a.limit()
			return "", false
		}
		return proposed.text, true
	}
	parts := strings.Split(p, "/")
	for j := range parts {
		info, err := a.root.Lstat(strings.Join(parts[:j+1], "/"))
		if errors.Is(err, fs.ErrNotExist) {
			level := "error"
			if optional {
				level = "info"
			}
			a.issue(level, "missing-file", p, "", 0)
			return "", false
		}
		if err != nil || info.Mode()&os.ModeSymlink != 0 || j == len(parts)-1 && !info.Mode().IsRegular() {
			a.issue("error", "unsafe-input", p, "", 0)
			return "", false
		}
	}
	f, err := a.root.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		a.issue("error", "open-failed", p, "", 0)
		return "", false
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		a.issue("error", "unsafe-input", p, "", 0)
		return "", false
	}
	b, err := io.ReadAll(io.LimitReader(f, int64(min(MaxFile, a.readLeft))+1))
	a.readLeft -= len(b)
	if err != nil || len(b) > MaxFile || a.readLeft < 0 {
		a.limit()
		return "", false
	}
	return string(b), true
}

func (a *analysis) load(p string, optional, raw, service bool, dest, upper Values) {
	text, ok := a.read(p, optional)
	if !ok {
		return
	}
	f := a.files[p]
	if (f.Interpolation && service) || (f.Service && !service) || (f.Service && f.Raw != raw) {
		a.issue("warning", "ambiguous-source", p, "", 0)
	}
	f.Path = p
	f.Service = f.Service || service
	f.Interpolation = f.Interpolation || !service
	f.Raw = f.Raw || raw
	a.files[p] = f
	d, issues := Parse(text, raw)
	for _, x := range issues {
		a.issue(x.Severity, x.Code, p, x.Key, x.Line)
	}
	a.definitions += len(d.entries)
	if a.definitions > MaxEntries {
		a.limit()
		return
	}
	a.apply(d, p, dest, upper)
}

func (a *analysis) supplied(m map[string]string, source string) Values {
	out := Values{}
	if len(m) > MaxEntries {
		a.limit()
		return out
	}
	for _, k := range slices.Sorted(maps.Keys(m)) {
		v := m[k]
		a.definitions++
		if len(v) > MaxFile || len(v) > a.remaining || a.definitions > MaxEntries {
			a.limit()
			break
		}
		if !composeinfo.ValidEnvKey(k) {
			a.issue("error", "invalid-key", source, "", 0)
			continue
		}
		a.remaining -= len(v)
		out[k] = Value{v, source, 0, true, a.sensitive(k)}
	}
	return out
}

// Analyze reads a project snapshot and returns sanitized findings. Invalid
// results may be partial and must never be treated as an approved configuration.
func Analyze(root string, o Options) Result {
	a := analysis{unsafeKey: map[*yaml.Node]bool{}, opts: o, files: map[string]File{}, used: map[string]bool{}, stack: map[string]bool{}, remaining: MaxTotal, readLeft: MaxTotal}
	a.Valid = true
	a.Services = map[string]Values{}
	a.Interpolation = Values{}
	if len(o.Proposed) > MaxFiles || len(o.ComposeFiles) > 32 || len(o.EnvFiles) > 64 || len(o.Candidates) > MaxFiles || len(o.Profiles) > 128 || len(o.SecretPatterns) > 64 {
		a.limit()
		return a.Result
	}
	for _, s := range o.SecretPatterns {
		if len(s) > 128 || s == "" {
			a.limit()
			return a.Result
		}
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		a.issue("error", "root-unavailable", "", "", 0)
		return a.Result
	}
	defer r.Close()
	a.root = r
	a.scan(".", 1)
	for _, p := range slices.Sorted(maps.Keys(o.Proposed)) {
		if !safe(p) {
			a.issue("error", "external-input", "", "", 0)
			continue
		}
		if _, exists := a.files[p]; !exists {
			a.files[p] = File{Path: p}
		}
	}
	shell := a.supplied(o.Shell, "shell")
	if o.EnvFiles == nil {
		if _, ok := a.files[".env"]; ok {
			a.load(".env", false, false, false, a.Interpolation, shell)
		} else if _, err := r.Lstat(".env"); !errors.Is(err, fs.ErrNotExist) {
			a.load(".env", false, false, false, a.Interpolation, shell)
		}
	} else {
		for _, p := range o.EnvFiles {
			a.load(p, false, false, false, a.Interpolation, shell)
		}
	}
	maps.Copy(a.Interpolation, shell)
	files := o.ComposeFiles
	if files == nil {
		for _, p := range []string{"compose.yaml", "compose.yml", "docker-compose.yaml", "docker-compose.yml"} {
			if _, err := r.Lstat(p); err == nil {
				files = append(files, p)
			}
		}
		if len(files) > 1 {
			a.issue("error", "ambiguous-compose", "", "", 0)
			files = nil
		}
		if len(files) == 1 {
			for _, p := range []string{"compose.override.yaml", "compose.override.yml", "docker-compose.override.yaml", "docker-compose.override.yml"} {
				if _, err := r.Lstat(p); err == nil {
					files = append(files, p)
				}
			}
			if len(files) > 2 {
				a.issue("error", "ambiguous-override", "", "", 0)
				files = nil
			}
		}
		if len(files) == 0 && a.Valid {
			a.issue("warning", "missing-compose", "", "", 0)
		}
	}
	if len(files) > 0 {
		a.project(files, a.Interpolation, 0)
	}
	for _, p := range slices.Sorted(maps.Keys(a.files)) {
		a.Files = append(a.Files, a.files[p])
	}
	a.finish()
	return a.Result
}
