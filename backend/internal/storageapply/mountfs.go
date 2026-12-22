// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package storageapply

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"homelab-control/backend/internal/safefile"
)

// MountFS is what the mount kinds read and change on the host.
type MountFS interface {
	// Superblock returns the 1024 bytes at offset of byID (zeros past its end).
	Superblock(byID string, offset int64) ([]byte, error)
	ReadFstab() (string, error)
	// WriteFstab copies the current table to FstabBackup, then replaces it.
	WriteFstab(text string) error
	// MountPoint checks path: it reports true when it must be created (its
	// parent exists), false when it is an empty directory that is not a
	// mount point. Anything else refuses.
	MountPoint(path string) (create bool, err error)
	MakeDir(path string) error
	RemoveDir(path string) error // only an empty directory
	// MountedAt reports the device number mounted at path, if any.
	MountedAt(path string) (rdev string, ok bool, err error)
	// SpecRdev resolves an fstab source (UUID=, LABEL=, PARTUUID=,
	// PARTLABEL=, /dev/...) to a device number, if it names one now.
	SpecRdev(spec string) (rdev string, ok bool)
}

const maxFstabBytes = 1 << 20

func (d Disks) Superblock(byID string, offset int64) ([]byte, error) {
	f, err := os.OpenFile(d.path(byID), os.O_RDONLY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, refuse(CodeUnavailable, "the disk could not be opened to read its filesystem")
	}
	defer f.Close()
	sb := make([]byte, superblockSize)
	if _, err := f.ReadAt(sb, offset); err != nil && !errors.Is(err, io.EOF) {
		return nil, unreadable("filesystem superblock")
	}
	return sb, nil
}

func (d Disks) ReadFstab() (string, error) {
	b, err := safefile.Read(d.path(FstabPath), maxFstabBytes)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", unreadable("/etc/fstab")
	}
	return string(b), nil
}

func (d Disks) WriteFstab(text string) error {
	if len(text) > maxFstabBytes {
		return errors.New("/etc/fstab would be too large")
	}
	if old, err := safefile.Read(d.path(FstabPath), maxFstabBytes); err == nil {
		if err := safefile.Write(d.path(FstabBackup), old, 0o644); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return safefile.Write(d.path(FstabPath), []byte(text), 0o644)
}

func (d Disks) MountPoint(path string) (bool, error) {
	if !ValidMountPath(path) {
		return false, refuse(CodeBadRequest, "the mount point must be one to three plain names under /mnt or /srv")
	}
	// Every existing component must be a real directory, not a link.
	parts := strings.Split(strings.Trim(path, "/"), "/")
	cur := ""
	for i, part := range parts {
		cur += "/" + part
		fi, err := os.Lstat(d.path(cur))
		if errors.Is(err, os.ErrNotExist) {
			if i != len(parts)-1 {
				return false, refuse(CodePolicy, filepath.Dir(path)+" does not exist; create it first or choose a shorter path")
			}
			return true, nil
		}
		if err != nil {
			return false, unreadable("mount point " + cur)
		}
		if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
			return false, refuse(CodePolicy, cur+" is not a plain directory")
		}
	}
	if _, ok, err := d.MountedAt(path); err != nil || ok {
		if err != nil {
			return false, err
		}
		return false, refuse(CodePolicy, path+" is already a mount point")
	}
	dir, err := os.Open(d.path(path))
	if err != nil {
		return false, unreadable("mount point " + path)
	}
	defer dir.Close()
	if names, _ := dir.Readdirnames(1); len(names) > 0 {
		return false, refuse(CodePolicy, path+" is not empty; files there would be hidden by the mount")
	}
	return false, nil
}

func (d Disks) MakeDir(path string) error {
	if !ValidMountPath(path) {
		return errors.New("invalid mount point")
	}
	if err := os.Mkdir(d.path(path), 0o755); err != nil {
		return err
	}
	return os.Chmod(d.path(path), 0o755) // the helper's umask is 0077
}

func (d Disks) RemoveDir(path string) error {
	if !ValidMountPath(path) {
		return errors.New("invalid mount point")
	}
	return syscall.Rmdir(d.path(path))
}

// MountedAt reads mountinfo: field 3 is maj:min, field 5 the mount point
// (octal-escaped, as in fstab). The last mount at a path is the visible one.
func (d Disks) MountedAt(path string) (string, bool, error) {
	text, err := readText(d.path("/proc/self/mountinfo"), 1<<22)
	if err != nil {
		return "", false, unreadable("mounts")
	}
	rdev, ok := "", false
	for _, line := range strings.Split(text, "\n") {
		f := strings.Fields(line)
		if len(f) >= 5 && unescapeFstab(f[4]) == path {
			rdev, ok = f[2], true
			if r := mountSource(f, d.sourceRdev); r != "" { // Btrfs: field 3 is anonymous
				rdev = r
			}
		}
	}
	return rdev, ok, nil
}

func (d Disks) SpecRdev(spec string) (string, bool) {
	link := ""
	switch {
	case strings.HasPrefix(spec, "UUID="):
		link = "/dev/disk/by-uuid/" + strings.ToLower(strings.Trim(spec[5:], `"`))
	case strings.HasPrefix(spec, "LABEL="):
		link = "/dev/disk/by-label/" + strings.Trim(spec[6:], `"`)
	case strings.HasPrefix(spec, "PARTUUID="):
		link = "/dev/disk/by-partuuid/" + strings.ToLower(strings.Trim(spec[9:], `"`))
	case strings.HasPrefix(spec, "PARTLABEL="):
		link = "/dev/disk/by-partlabel/" + strings.Trim(spec[10:], `"`)
	case strings.HasPrefix(spec, "/dev/"):
		link = spec
	default:
		return "", false
	}
	if strings.Contains(link, "..") {
		return "", false
	}
	rdev, ok, err := rdevOf(d.path(unescapeFstab(link)))
	return rdev, err == nil && ok
}

// NoMountFS is a MountFS for a host or test that offers no mounts: every
// call refuses, so a mount kind cannot run on it.
type NoMountFS struct{}

var errNoMounts = refuse(CodeUnavailable, "mounts are not available here")

func (NoMountFS) Superblock(string, int64) ([]byte, error) { return nil, errNoMounts }
func (NoMountFS) ReadFstab() (string, error)               { return "", errNoMounts }
func (NoMountFS) WriteFstab(string) error                  { return errNoMounts }
func (NoMountFS) MountPoint(string) (bool, error)          { return false, errNoMounts }
func (NoMountFS) MakeDir(string) error                     { return errNoMounts }
func (NoMountFS) RemoveDir(string) error                   { return errNoMounts }
func (NoMountFS) MountedAt(string) (string, bool, error)   { return "", false, errNoMounts }
func (NoMountFS) SpecRdev(string) (string, bool)           { return "", false }
