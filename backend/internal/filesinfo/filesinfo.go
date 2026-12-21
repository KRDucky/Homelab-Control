// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

// Package filesinfo lists directory entries under administrator-allow-listed
// confined roots (file-manager first checkpoint). hc-api stays unprivileged
// and does not spawn: each List opens the jail with O_NOFOLLOW|O_DIRECTORY
// and walks RelPath components with openat+O_NOFOLLOW. There is no broker
// operation (ADR 0008 forbids a generic path-taking file-read).
package filesinfo

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"homelab-control/backend/internal/fileroots"
)

// DefaultPath is the administrator's confined-root allow-list.
const DefaultPath = fileroots.DefaultPath

// MaxEntries is the directory listing cap. A directory with more entries is
// refused rather than truncated.
const MaxEntries = 4096

const maxRel = 4096

// ErrUnsafe marks a setting file with unsafe ownership or permissions.
var ErrUnsafe = fileroots.ErrUnsafe

// Sentinel errors mapped by the API.
var (
	ErrUnavailable = errors.New("no browseable file roots are configured")
	ErrUnknownRoot = errors.New("unknown file root")
	ErrBadPath     = errors.New("path is not a confined relative path")
	ErrEscape      = errors.New("path is outside the confined root")
	ErrPermission  = errors.New("path is not readable")
	ErrNotDir      = errors.New("path is not a directory")
	ErrTooMany     = errors.New("directory has too many entries")
)

// Root is one allow-listed jail; PublicRoot is its API view.
type (
	Root       = fileroots.Root
	PublicRoot = fileroots.PublicRoot
)

// Entry is metadata of one directory member. It never includes file contents
// or a symlink target (an absolute target would leak a host path).
type Entry struct {
	Name  string `json:"name"`
	Dir   bool   `json:"dir"`
	Size  int64  `json:"size"`
	Owner string `json:"owner"`
	Mode  string `json:"mode"`
	Mtime string `json:"mtime"`
}

// Set is the effective allow-list. The zero value has no roots (fail closed).
type Set struct{ fileroots.Set }

// Load reads the setting; see fileroots.Load.
func Load(path string, requireRoot bool) (Set, error) {
	s, err := fileroots.Load(path, requireRoot)
	return Set{s}, err
}

// Parse validates setting bytes; see fileroots.Parse.
func Parse(b []byte) (Set, error) {
	s, err := fileroots.Parse(b)
	return Set{s}, err
}

// LoadOrFailClosed never returns an error; see fileroots.LoadOrFailClosed.
func LoadOrFailClosed(path string, requireRoot bool) Set {
	return Set{fileroots.LoadOrFailClosed(path, requireRoot)}
}

// RelPath validates a caller-supplied relative path inside a jail. Empty is
// the jail root. Extra slashes, "..", absolute paths and NUL are refused
// before anything is opened.
func RelPath(p string) (string, error) {
	if p == "" || p == "." {
		return ".", nil
	}
	if len(p) > maxRel || strings.Contains(p, "\x00") || strings.Contains(p, "\\") {
		return "", ErrBadPath
	}
	if filepath.IsAbs(p) || strings.HasPrefix(p, "/") || strings.Contains(p, "//") {
		return "", ErrBadPath
	}
	for _, c := range strings.Split(strings.TrimSuffix(p, "/"), "/") {
		if c == ".." {
			return "", ErrEscape
		}
		if c == "" || c == "." {
			return "", ErrBadPath
		}
	}
	cleaned := path.Clean(p)
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", ErrEscape
	}
	if cleaned != p && cleaned+"/" != p {
		return "", ErrBadPath
	}
	return cleaned, nil
}

// List returns metadata for entries of root id at relative path. It never
// follows a symlink (O_NOFOLLOW) and never reads file contents. The jail is
// reopened each call with O_NOFOLLOW so a post-Load symlink swap is refused.
// The second result is the number of names omitted because they are not
// faithfully representable (invalid UTF-8) or not navigable (a backslash).
func (s Set) List(id, rel string) ([]Entry, int, error) {
	r, ok := s.Resolve(id)
	if !ok {
		if !s.BrowseAvailable() {
			return nil, 0, ErrUnavailable
		}
		return nil, 0, ErrUnknownRoot
	}
	rel, err := RelPath(rel)
	if err != nil {
		return nil, 0, err
	}
	jail, err := os.OpenFile(r.Path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY, 0)
	if err != nil {
		return nil, 0, mapOpenErr(err)
	}
	defer jail.Close()
	dir := jail
	if rel != "." {
		d, err := walkRel(jail, rel)
		if err != nil {
			return nil, 0, mapOpenErr(err)
		}
		defer d.Close()
		dir = d
	}
	ents, err := dir.ReadDir(MaxEntries + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, 0, err
	}
	if len(ents) > MaxEntries {
		return nil, 0, ErrTooMany
	}
	dfd := int(dir.Fd())
	out := make([]Entry, 0, len(ents))
	omitted := 0
	permFailed := false
	for _, de := range ents {
		name := de.Name()
		if name == "" || name == "." || name == ".." {
			continue
		}
		// Omit names the JSON layer cannot represent faithfully (invalid UTF-8
		// becomes an ambiguous U+FFFD) or that RelPath refuses (a backslash),
		// so the listing never advertises an unnavigable or colliding row; the
		// caller surfaces the count instead of a silent empty listing.
		if !utf8.ValidString(name) || strings.Contains(name, "\\") {
			omitted++
			continue
		}
		e, err := statEntry(dfd, name)
		if err != nil {
			if errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM) {
				permFailed = true
				omitted++
			}
			continue
		}
		out = append(out, e)
	}
	// A readable but non-searchable directory (mode r--) lists names, yet every
	// Fstatat fails with EACCES/EPERM. Report that instead of a misleading
	// empty 200. Non-permission stat failures (e.g. a racing unlink) are
	// tolerated as before, so a torn listing is not an access error.
	if len(out) == 0 && permFailed {
		return nil, 0, ErrPermission
	}
	return out, omitted, nil
}

// walkRel opens each RelPath component from jail with openat+O_NOFOLLOW.
// A last-component symlink is never a directory. Intermediate names use
// the same flags, so they are not followed either.
func walkRel(jail *os.File, rel string) (*os.File, error) {
	cur := jail
	owned := false
	for _, name := range strings.Split(rel, "/") {
		next, err := openatDir(cur, name)
		if owned {
			_ = cur.Close()
		}
		if err != nil {
			return nil, err
		}
		cur = next
		owned = true
	}
	return cur, nil
}

func openatDir(parent *os.File, name string) (*os.File, error) {
	fd, err := unix.Openat(int(parent.Fd()), name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

func mapOpenErr(err error) error {
	if errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENOTDIR) {
		return ErrNotDir
	}
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOENT) {
		return ErrUnknownRoot
	}
	if errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM) || errors.Is(err, fs.ErrPermission) {
		return ErrPermission
	}
	var pe *os.PathError
	if errors.As(err, &pe) {
		msg := pe.Err.Error()
		if strings.Contains(msg, "escaped") || strings.Contains(msg, "outside") {
			return ErrEscape
		}
	}
	// Unexpected errors must not look like a successful jail denial of "..".
	return err
}

func statEntry(dirfd int, name string) (Entry, error) {
	var st unix.Stat_t
	if err := unix.Fstatat(dirfd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return Entry{}, err
	}
	return entryFromStat(name, &st), nil
}

func entryFromStat(name string, st *unix.Stat_t) Entry {
	mode := unixMode(uint32(st.Mode))
	sec, nsec := st.Mtim.Unix()
	e := Entry{
		Name:  name,
		Dir:   mode.IsDir(),
		Size:  int64(st.Size),
		Owner: fmt.Sprintf("%d:%d", st.Uid, st.Gid),
		Mode:  mode.String(),
		Mtime: time.Unix(sec, nsec).UTC().Format(time.RFC3339),
	}
	if mode&os.ModeSymlink != 0 {
		e.Dir = false
	}
	return e
}

func unixMode(m uint32) os.FileMode {
	mode := os.FileMode(m & 0o777)
	switch m & syscall.S_IFMT {
	case syscall.S_IFBLK:
		mode |= os.ModeDevice
	case syscall.S_IFCHR:
		mode |= os.ModeDevice | os.ModeCharDevice
	case syscall.S_IFDIR:
		mode |= os.ModeDir
	case syscall.S_IFIFO:
		mode |= os.ModeNamedPipe
	case syscall.S_IFLNK:
		mode |= os.ModeSymlink
	case syscall.S_IFSOCK:
		mode |= os.ModeSocket
	}
	if m&syscall.S_ISUID != 0 {
		mode |= os.ModeSetuid
	}
	if m&syscall.S_ISGID != 0 {
		mode |= os.ModeSetgid
	}
	if m&syscall.S_ISVTX != 0 {
		mode |= os.ModeSticky
	}
	return mode
}
