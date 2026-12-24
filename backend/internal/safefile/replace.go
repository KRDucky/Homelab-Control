// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package safefile

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// ErrChanged is returned by Replace when the file no longer holds the content
// the caller read and planned against. Nothing was written.
var ErrChanged = errors.New("the file changed since it was read")

// ErrBusy is returned when another writer held the directory lock past
// LockTimeout. Nothing was written.
var ErrBusy = errors.New("another program held the file's lock too long")

// ErrUnsynced is returned by Replace and Remove when the change was made but
// its directory could not be flushed: path is as asked now, and a power loss
// may bring the old content back.
var ErrUnsynced = errors.New("the file was changed, but the change could not be flushed to disk")

// syncDir flushes a rename in dir to disk. A test seam.
var syncDir = func(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// beforeCheck runs between the temporary file's sync and the final content
// check. A test seam.
var beforeCheck = func() {}

// LockTimeout bounds the wait for the directory lock. A variable for tests.
var LockTimeout = 10 * time.Second

// lockDir opens path's directory and takes an exclusive flock on it, waiting
// at most LockTimeout.
func lockDir(path string) (*os.File, error) {
	dir, err := os.OpenFile(filepath.Dir(path), os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(LockTimeout)
	for {
		err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return dir, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			dir.Close()
			return nil, err
		}
		if time.Now().After(deadline) {
			dir.Close()
			return nil, ErrBusy
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// matches reports whether path still holds expected (nil: does not exist).
func matches(path string, expected []byte, max int64) error {
	current, err := Read(path, max)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if expected != nil {
			return ErrChanged
		}
		return nil
	case err != nil:
		return err
	case expected == nil || !bytes.Equal(current, expected):
		return ErrChanged
	}
	return nil
}

// Remove deletes path only if it still holds expected, under the same lock
// as Replace. It is how a writer undoes a file it created.
func Remove(path string, expected []byte, max int64) error {
	dir, err := lockDir(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	if expected == nil {
		return errors.New("safefile.Remove needs the expected content")
	}
	if err := matches(path, expected, max); err != nil {
		return err
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	if err := syncDir(filepath.Dir(path)); err != nil {
		return fmt.Errorf("%w: %v", ErrUnsynced, err)
	}
	return nil
}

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
// are unique, so concurrent writers never share one. The content is compared
// once more right before the rename; a program that writes the file without
// the lock can still change it between that check and the rename (a window of
// one rename system call).
func Replace(path, backup string, expected, data []byte, max int64) error {
	if int64(len(data)) > max {
		return ErrTooLarge
	}
	dir, err := lockDir(path)
	if err != nil {
		return err
	}
	defer dir.Close() // closing releases the lock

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
			if err := writeUnique(backup, current, 0o600, -1, -1, nil); err != nil {
				// %v: ErrUnsynced here would claim that path was replaced.
				return fmt.Errorf("the backup could not be written: %v", err)
			}
		}
	}
	return writeUnique(path, data, mode, uid, gid, func() error { return matches(path, expected, max) })
}

// writeUnique writes data to a new temporary file beside path with the given
// mode and owner, syncs it, runs check (if any) and renames it over path.
func writeUnique(path string, data []byte, mode os.FileMode, uid, gid int, check func() error) error {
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
	beforeCheck()
	if check != nil {
		if err := check(); err != nil {
			_ = os.Remove(tmp)
			return err
		}
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := syncDir(filepath.Dir(path)); err != nil {
		return fmt.Errorf("%w: %v", ErrUnsynced, err)
	}
	return nil
}
