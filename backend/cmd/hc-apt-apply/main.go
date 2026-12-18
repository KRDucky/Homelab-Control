// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

// Command hc-apt-apply is the opt-in APT configuration helper (owner
// authorization 2026-11-24). It reads one JSON request from the socket,
// validates it again, and writes only the managed APT settings file or the
// archive URI of a vendor source file, after a backup, or (M12-2a) Docker's
// pinned keyring and docker.sources, only when they do not exist yet. It
// executes no programs and has no network. It is not started unless
// /etc/homelab-control/apt-apply.enabled exists.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"time"

	"homelab-control/backend/internal/aptapply"
	"homelab-control/backend/internal/dockerinstall"
	"homelab-control/backend/internal/safefile"
)

const (
	maxRequestBytes  = 64 << 10
	maxResponseBytes = 16 << 10
)

func main() {
	if err := run(os.Stdin, os.Stdout, "", time.Now); err != nil {
		fmt.Fprintln(os.Stderr, "hc-apt-apply:", err.Error())
		os.Exit(1)
	}
}

func run(in io.Reader, out io.Writer, root string, now func() time.Time) error {
	b, err := io.ReadAll(io.LimitReader(in, maxRequestBytes+1))
	if err != nil {
		return err
	}
	if len(b) > maxRequestBytes {
		return errors.New("request too large")
	}
	var req aptapply.Request
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return err
	}
	body, err := json.Marshal(execute(req, root, now))
	if err != nil {
		return err
	}
	body = append(body, '\n')
	if len(body) > maxResponseBytes {
		return errors.New("response too large")
	}
	_, err = out.Write(body)
	return err
}

func result(ok bool, msg string) aptapply.Result {
	return aptapply.Result{Version: aptapply.ProtocolVersion, OK: ok, Message: msg}
}

func under(root, abs string) string { return root + abs }

func execute(req aptapply.Request, root string, now func() time.Time) aptapply.Result {
	if err := aptapply.Validate(req); err != nil {
		return result(false, "request refused")
	}
	if req.Action == aptapply.ActionDockerSource {
		return dockerSource(root, runtime.GOARCH)
	}
	target := under(root, req.Target())
	old, err := safefile.Read(target, aptapply.MaxFileBytes)
	exists := err == nil
	switch {
	case err != nil && !os.IsNotExist(err):
		return result(false, "the target file cannot be read safely (symlink, not a regular file or too large)")
	case exists && !ownedByRoot(target):
		return result(false, "the target file is not owned by root")
	}
	cur := ""
	if exists {
		cur = aptapply.Digest(old)
	}
	if cur != req.Digest {
		return result(false, "the file changed since the plan was made; nothing was written")
	}
	var next []byte
	changed := 1
	switch req.Action {
	case aptapply.ActionConfWrite:
		s, err := aptapply.Render(req.Tunables)
		if err != nil {
			return result(false, "request refused")
		}
		next = []byte(s)
	case aptapply.ActionConfRemove:
		if !exists {
			return result(false, "the managed settings file does not exist")
		}
	case aptapply.ActionMirrorSet:
		if !exists {
			return result(false, "the source file does not exist")
		}
		d, err := aptapply.ReadOSRelease(root)
		if err != nil {
			return result(false, "os-release cannot be read")
		}
		s, n, err := aptapply.SetMirror(req.File, string(old), d, req.From, req.To)
		if err != nil {
			return result(false, "the source file cannot be edited safely; nothing was written")
		}
		next, changed = []byte(s), n
	}
	res := result(true, "")
	res.Changed = changed
	if exists {
		name, err := backup(root, req.Target(), old, now())
		if err != nil {
			return result(false, "the backup could not be written; nothing was changed")
		}
		res.Backup = name
	}
	if req.Action == aptapply.ActionConfRemove {
		if err := os.Remove(target); err != nil {
			return result(false, "the managed settings file could not be removed")
		}
		if _, err := os.Lstat(target); !os.IsNotExist(err) {
			return result(false, "the managed settings file is still present")
		}
		res.Message = "The managed settings file was removed; APT uses the rest of its configuration."
		return res
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return result(false, "the target directory is missing")
	}
	if err := safefile.Write(target, next, 0o644); err != nil {
		return result(false, "the file could not be written; the previous content is unchanged")
	}
	got, err := safefile.Read(target, aptapply.MaxFileBytes)
	if err != nil || !bytes.Equal(got, next) {
		return result(false, "the written file does not read back as planned; restore it from the backup")
	}
	res.Digest = aptapply.Digest(next)
	res.Message = "Written."
	return res
}

// rootUID is the owner a target file must have; tests set their own uid.
var rootUID uint32

func ownedByRoot(path string) bool {
	fi, err := os.Lstat(path)
	if err != nil {
		return false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && st.Uid == rootUID
}

// backup writes old to BackupDir/<base>.<UTC time>.bak (0600) and keeps the
// newest KeepBackups backups of that file. It returns the backup file name.
func backup(root, target string, old []byte, t time.Time) (string, error) {
	dir := under(root, aptapply.BackupDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	base := filepath.Base(target)
	name := base + "." + t.UTC().Format("20060102T150405.000000000Z") + ".bak"
	if err := safefile.Write(filepath.Join(dir, name), old, 0o600); err != nil {
		return "", err
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return name, nil
	}
	var mine []string
	for _, e := range ents {
		if e.Type().IsRegular() && strings.HasPrefix(e.Name(), base+".") && strings.HasSuffix(e.Name(), ".bak") {
			mine = append(mine, e.Name())
		}
	}
	sort.Strings(mine)
	for len(mine) > aptapply.KeepBackups {
		_ = os.Remove(filepath.Join(dir, mine[0]))
		mine = mine[1:]
	}
	return name, nil
}

// dockerSource writes Docker's keyring and docker.sources (M12-2a). It checks
// the shipped key against the pinned SHA-256 and fingerprint first, and
// writes nothing when the check fails, when docker.sources or docker.list
// exists, or when the keyring exists with anything but the pinned key. An
// existing keyring with exactly the pinned key is reused, not rewritten.
func dockerSource(root, goarch string) aptapply.Result {
	osr, err := safefile.Read(under(root, "/usr/lib/os-release"), 64<<10)
	if err != nil {
		osr, err = safefile.Read(under(root, aptapply.OSRelease), 64<<10)
	}
	if err != nil {
		return result(false, "os-release cannot be read")
	}
	d := dockerinstall.ParseOSRelease(string(osr))
	d.Arch = dockerinstall.DebArch(goarch)
	if !d.HasDockerSuite() {
		return result(false, "Docker's repository has no verified suite for this release; nothing was written")
	}
	key, err := safefile.Read(under(root, dockerinstall.ShippedKeyPath), dockerinstall.MaxKeyBytes)
	if err != nil {
		return result(false, "the shipped Docker key cannot be read; nothing was written")
	}
	if err := dockerinstall.CheckShippedKey(key); err != nil {
		return result(false, "the shipped Docker key is not the pinned key; nothing was written")
	}
	for _, p := range []string{dockerinstall.SourcesPath, dockerinstall.ListPath} {
		if _, err := os.Lstat(under(root, p)); !os.IsNotExist(err) {
			return result(false, p+" already exists; it is not overwritten")
		}
	}
	res := result(true, "")
	keyring := under(root, dockerinstall.KeyringPath)
	old, err := safefile.Read(keyring, dockerinstall.MaxKeyBytes)
	switch {
	case err == nil:
		keys, perr := dockerinstall.ParseKeys(old)
		if perr != nil || !dockerinstall.KeyMatches(keys) || !ownedByRoot(keyring) {
			return result(false, dockerinstall.KeyringPath+" exists with another key; it is not overwritten")
		}
	case os.IsNotExist(err):
		// The unit's UMask is 0077; APT reads keyrings as _apt, so a directory
		// this helper creates is set to 0755 explicitly (an existing one is left alone).
		dir := filepath.Dir(keyring)
		if err := os.Mkdir(dir, 0o755); err == nil {
			if err := os.Chmod(dir, 0o755); err != nil {
				return result(false, "the keyring directory cannot be made readable; nothing was written")
			}
		} else if !os.IsExist(err) {
			return result(false, "the keyring directory cannot be created; nothing was written")
		}
		if err := safefile.Write(keyring, key, 0o644); err != nil {
			return result(false, "the keyring could not be written; nothing else was written")
		}
		if got, err := safefile.Read(keyring, dockerinstall.MaxKeyBytes); err != nil || !bytes.Equal(got, key) {
			return result(false, "the keyring does not read back as the shipped key")
		}
		res.Changed++
	default:
		return result(false, dockerinstall.KeyringPath+" cannot be read safely; it is not overwritten")
	}
	src := []byte(dockerinstall.RenderSources(d))
	target := under(root, dockerinstall.SourcesPath)
	if err := safefile.Write(target, src, 0o644); err != nil {
		return result(false, "docker.sources could not be written")
	}
	if got, err := safefile.Read(target, aptapply.MaxFileBytes); err != nil || !bytes.Equal(got, src) {
		return result(false, "docker.sources does not read back as planned")
	}
	res.Changed++
	res.Digest = aptapply.Digest(src)
	res.Message = "Wrote " + dockerinstall.SourcesPath
	if res.Changed == 2 {
		res.Message += " and " + dockerinstall.KeyringPath
	} else {
		res.Message += "; reused " + dockerinstall.KeyringPath
	}
	res.Message += "."
	return res
}
