// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package filesinfo

import (
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"syscall"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

// M12-2 directory picker (docs/m12/APP-STORE-AND-COMPOSE-MANAGER.md,
// "Directory picker (API)"): directories only, with owner, mode, whether
// they are empty, free space and the filesystem (device) they are on. Same
// confined jail and O_NOFOLLOW walk as List; symlinks are never listed or
// followed.

// MaxEmptyChecks bounds how many subdirectories are opened to tell whether
// they are empty; later entries report Empty as unknown (nil).
const MaxEmptyChecks = 512

// DirInfo describes one directory.
type DirInfo struct {
	Name  string `json:"name"`
	Owner string `json:"owner"`
	Mode  string `json:"mode"`
	// Empty is nil when it could not be checked (unreadable or past
	// MaxEmptyChecks).
	Empty *bool `json:"empty"`
	// Device is the filesystem's major:minor; equal devices are one filesystem.
	Device string `json:"device"`
	// FreeBytes is space available to unprivileged users; nil when unknown.
	FreeBytes *uint64 `json:"freeBytes"`
}

// DirListing is a directory and its subdirectories.
type DirListing struct {
	Self    DirInfo   `json:"self"`
	Entries []DirInfo `json:"entries"`
	// Omitted counts names that cannot be represented or navigated.
	Omitted int `json:"omitted"`
}

func dirInfo(name string, fd int, st *unix.Stat_t, free map[uint64]*uint64) DirInfo {
	d := DirInfo{Name: name, Owner: fmt.Sprintf("%d:%d", st.Uid, st.Gid), Mode: fmt.Sprintf("%04o", st.Mode&0o7777),
		Device: fmt.Sprintf("%d:%d", unix.Major(st.Dev), unix.Minor(st.Dev))}
	if v, ok := free[st.Dev]; ok {
		d.FreeBytes = v
	} else if fd >= 0 {
		var sfs unix.Statfs_t
		if unix.Fstatfs(fd, &sfs) == nil {
			v := sfs.Bavail * uint64(sfs.Bsize)
			free[st.Dev] = &v
			d.FreeBytes = &v
		}
	}
	return d
}

// ListDirs lists the subdirectories of root id at rel.
func (s Set) ListDirs(id, rel string) (DirListing, error) {
	dir, done, err := s.openDir(id, rel)
	if err != nil {
		return DirListing{}, err
	}
	defer done()
	var self unix.Stat_t
	dfd := int(dir.Fd())
	if err := unix.Fstat(dfd, &self); err != nil {
		return DirListing{}, mapOpenErr(err)
	}
	free := map[uint64]*uint64{}
	out := DirListing{Self: dirInfo(".", dfd, &self, free), Entries: []DirInfo{}}
	names, err := dir.Readdirnames(MaxEntries + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return DirListing{}, mapOpenErr(err)
	}
	if len(names) > MaxEntries {
		return DirListing{}, ErrTooMany
	}
	sort.Strings(names)
	checks := 0
	for _, name := range names {
		if !utf8.ValidString(name) || strings.Contains(name, "\\") {
			out.Omitted++
			continue
		}
		var st unix.Stat_t
		if unix.Fstatat(dfd, name, &st, unix.AT_SYMLINK_NOFOLLOW) != nil || st.Mode&unix.S_IFMT != unix.S_IFDIR {
			continue
		}
		fd := -1
		if checks < MaxEmptyChecks {
			checks++
			if cfd, err := unix.Openat(dfd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0); err == nil {
				fd = cfd
			}
		}
		info := dirInfo(name, fd, &st, free)
		if fd >= 0 {
			f := os.NewFile(uintptr(fd), name)
			n, rerr := f.Readdirnames(1)
			if rerr == nil || errors.Is(rerr, io.EOF) {
				empty := len(n) == 0
				info.Empty = &empty
			}
			_ = f.Close()
		}
		out.Entries = append(out.Entries, info)
	}
	if len(out.Entries) == 0 && out.Omitted == 0 && len(names) > 0 {
		// Names were readable but none could be stat'ed: not searchable.
		var probe unix.Stat_t
		if err := unix.Fstatat(dfd, names[0], &probe, unix.AT_SYMLINK_NOFOLLOW); errors.Is(err, syscall.EACCES) {
			return DirListing{}, ErrPermission
		}
	}
	return out, nil
}
