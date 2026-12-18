// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package composeexec

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"homelab-control/backend/internal/composeinfo"
)

// keepBackups is how many edit backups are kept per project.
const keepBackups = 20

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// sibling names a hidden temporary file next to rel.
func sibling(rel, tag string) string {
	dir, base := path.Split(rel)
	return dir + "." + strings.TrimPrefix(base, ".") + ".hc-" + tag + "-" + randHex(6)
}

// ownerOf returns the uid, gid and permission bits of rel, or of the project
// directory when rel does not exist (a new .env).
func ownerOf(root *os.Root, rel string) (uid, gid int, perm os.FileMode, exists bool, err error) {
	st, err := root.Lstat(rel)
	if err == nil {
		s, ok := st.Sys().(*syscall.Stat_t)
		if !ok {
			return 0, 0, 0, false, errors.New("no owner")
		}
		return int(s.Uid), int(s.Gid), st.Mode().Perm(), true, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return 0, 0, 0, false, err
	}
	st, err = root.Lstat(".")
	if err != nil {
		return 0, 0, 0, false, err
	}
	s, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, 0, false, errors.New("no owner")
	}
	return int(s.Uid), int(s.Gid), 0o600, false, nil
}

// createExclusive writes text to a new file name (never following or
// replacing anything), owned like rel, and returns after fsync.
func (h *Helper) createExclusive(root *os.Root, name, rel, text string, perm os.FileMode) error {
	uid, gid, operm, exists, err := ownerOf(root, rel)
	if err != nil {
		return err
	}
	if perm == 0 {
		perm = operm
	}
	if rel == composeinfo.EnvFile {
		perm = 0o600 // .env holds secrets (design: .env 0600)
	}
	if !exists && rel != composeinfo.EnvFile {
		return errors.New("the file no longer exists")
	}
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return err
	}
	ok := false
	defer func() {
		if !ok {
			f.Close()
			_ = root.Remove(name)
		}
	}()
	if h.Chown {
		if err := f.Chown(uid, gid); err != nil {
			return err
		}
	}
	if err := f.Chmod(perm); err != nil {
		return err
	}
	if _, err := f.WriteString(text); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	ok = true
	return nil
}

// candidate writes a validation copy next to rel and returns its name.
func (h *Helper) candidate(pr *project, rel, text string) (string, error) {
	name := sibling(rel, "check")
	// The candidate is read by docker compose, which runs as the endpoint's
	// user for a rootless endpoint: keep the original owner, mode 0600.
	if err := h.createExclusive(pr.root, name, rel, text, 0o600); err != nil {
		return "", errors.New("a temporary file could not be created in the project directory")
	}
	return name, nil
}

// writeFile replaces rel atomically: a new sibling with the original owner
// and mode, fsync, rename over rel, fsync the directory. rename replaces the
// directory entry itself, so a symlink planted at rel is replaced, never
// followed; os.Root keeps every path inside the project directory.
func (h *Helper) writeFile(pr *project, rel string, existed bool, text string) error {
	if !existed && rel != composeinfo.EnvFile {
		return errors.New("the file no longer exists")
	}
	if existed {
		if st, err := pr.root.Lstat(rel); err != nil || !st.Mode().IsRegular() {
			return errors.New("the file is no longer a regular file")
		}
	} else if _, err := pr.root.Lstat(rel); err == nil {
		return errors.New(".env was created meanwhile")
	}
	name := sibling(rel, "new")
	if err := h.createExclusive(pr.root, name, rel, text, 0); err != nil {
		return errors.New("the new file could not be created")
	}
	if err := pr.root.Rename(name, rel); err != nil {
		_ = pr.root.Remove(name)
		return errors.New("the new file could not be moved into place")
	}
	if d, err := pr.root.Open(path.Dir(rel)); err == nil {
		_ = d.Sync()
		d.Close()
	}
	return nil
}

// backup copies the current rel (if it exists) into the helper's private
// state directory and returns the backup path. Old backups beyond
// keepBackups per project are removed.
func (h *Helper) backup(pr *project, rel string) (string, error) {
	base := filepath.Join(h.StateDir, "backups", pr.ep.ID, pr.info.Name)
	if err := os.MkdirAll(base, 0o700); err != nil {
		return "", err
	}
	dir := filepath.Join(base, h.Now().UTC().Format("20060102T150405Z")+"-"+randHex(3))
	if err := os.Mkdir(dir, 0o700); err != nil {
		return "", err
	}
	dst := filepath.Join(dir, strings.ReplaceAll(rel, "/", "__"))
	b, err := readSmall(pr.root, rel, 1<<20)
	switch {
	case errors.Is(err, os.ErrNotExist):
		b = nil
		dst += ".absent"
	case err != nil:
		return "", err
	}
	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return "", err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return "", err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	prune(base)
	return dst, nil
}

func prune(base string) {
	ents, err := os.ReadDir(base)
	if err != nil || len(ents) <= keepBackups {
		return
	}
	names := []string{}
	for _, e := range ents {
		if e.IsDir() {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	for _, n := range names[:max(0, len(names)-keepBackups)] {
		_ = os.RemoveAll(filepath.Join(base, n))
	}
}

// updateStore changes the adoption record under an exclusive lock and
// replaces the file atomically (root, 0600).
func (h *Helper) updateStore(change func(*composeinfo.AdoptionStore)) error {
	if err := os.MkdirAll(h.StateDir, 0o711); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(h.StateDir, "adoptions.lock"), os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	store, err := h.Probe.LoadAdoptions()
	if err != nil {
		return err
	}
	change(&store)
	store.Version = 1
	if len(store.Projects) > composeinfo.MaxAdoptions {
		return errors.New("too many adopted projects")
	}
	b, err := json.MarshalIndent(store, "", "  ")
	if err != nil {
		return err
	}
	target := h.Probe.HostPath(composeinfo.AdoptionPath)
	tmp := target + ".new-" + randHex(4)
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	f.Close()
	if err := os.Rename(tmp, target); err != nil {
		os.Remove(tmp)
		return err
	}
	if d, err := os.Open(filepath.Dir(target)); err == nil {
		_ = d.Sync()
		d.Close()
	}
	return nil
}
