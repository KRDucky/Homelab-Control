// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package safefile

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// ErrChanged is returned by Replace when the file no longer holds the content
// the caller read and planned against. Nothing was written.
var ErrChanged = errors.New("the file changed since it was read")

// Replace replaces path with data only if it still holds expected (nil
// expected: path must not exist). Every Homelab Control writer of a shared
// file goes through Replace, which holds an exclusive flock on the file's
// directory for the whole compare, backup and rename, so two helpers cannot
// interleave; an edit by another program after the read is refused rather
// than overwritten.
//
// The new file keeps the old one's mode, owner and group (0644 when it is
// new), so a table restricted to root stays restricted. When backup is not
// empty the old content is first copied there with mode 0600. Temporary files
// are unique, so concurrent writers never share one.
func Replace(path, backup string, expected, data []byte, max int64) error {
	if int64(len(data)) > max {
		return ErrTooLarge
	}
	dir, err := os.OpenFile(filepath.Dir(path), os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer syscall.Flock(int(dir.Fd()), syscall.LOCK_UN) //nolint:errcheck // released on close anyway

	mode, uid, gid := os.FileMode(0o644), -1, -1
	current, err := Read(path, max)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if expected != nil {
			return ErrChanged
		}
	case err != nil:
		return err
	case expected == nil || !bytes.Equal(current, expected):
		return ErrChanged
	default:
		fi, err := os.Lstat(path)
		if err != nil {
			return err
		}
		mode = fi.Mode().Perm()
		if st, ok := fi.Sys().(*syscall.Stat_t); ok {
			uid, gid = int(st.Uid), int(st.Gid)
		}
		if backup != "" {
			if err := writeUnique(backup, current, 0o600, -1, -1); err != nil {
				return err
			}
		}
	}
	return writeUnique(path, data, mode, uid, gid)
}

// writeUnique writes data to a new temporary file beside path with the given
// mode and owner, syncs it and renames it over path.
func writeUnique(path string, data []byte, mode os.FileMode, uid, gid int) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".hc-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	fail := func(err error) error {
		f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if _, err := f.Write(data); err != nil {
		return fail(err)
	}
	// CreateTemp makes the file 0600; set the mode exactly, past the umask.
	if err := f.Chmod(mode); err != nil {
		return fail(err)
	}
	if uid >= 0 {
		if err := f.Chown(uid, gid); err != nil {
			return fail(err)
		}
	}
	if err := f.Sync(); err != nil {
		return fail(err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
