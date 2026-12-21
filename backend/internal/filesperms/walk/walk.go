// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

// Package walk is the hc-files-perms walk engine: it opens every path
// component with O_NOFOLLOW, refuses protected paths and changes owner,
// group and mode through file descriptors. Only cmd/hc-files-perms links
// it (guard: TestFilesPermsHelperConfined); the broker and hc-api use the
// request model in package filesperms.
package walk

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strconv"
	"strings"
	"syscall"

	"homelab-control/backend/internal/filesperms"
)

// The helper runs as root, so it links the standard library only (ADR 0006).
// These Linux values are not exported by package syscall; they are the uapi
// values on amd64 and arm64.
const (
	oPath       = 0x200000 // O_PATH
	atEmptyPath = 0x1000   // AT_EMPTY_PATH
)

// statEntry opens name in dirfd as an O_PATH descriptor without following a
// final symlink (an O_PATH|O_NOFOLLOW open of a symlink yields the link) and
// stats that descriptor. Package syscall exports no fstatat on every
// architecture; the descriptor is handed to openEntry so the walk costs no
// more system calls than fstatat followed by an open. The caller owns it.
func statEntry(dirfd int, name string, st *syscall.Stat_t) (int, error) {
	fd, err := syscall.Openat(dirfd, name, oPath|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	if err := syscall.Fstat(fd, st); err != nil {
		_ = syscall.Close(fd)
		return -1, err
	}
	return fd, nil
}

// lstatAt stats name in dirfd without following a final symlink.
func lstatAt(dirfd int, name string, st *syscall.Stat_t) error {
	fd, err := statEntry(dirfd, name, st)
	if err == nil {
		_ = syscall.Close(fd)
	}
	return err
}

// major and minor split a Linux dev_t (glibc's encoding).
func major(d uint64) uint32 { return uint32((d&0x00000000000fff00)>>8 | (d&0xfffff00000000000)>>32) }
func minor(d uint64) uint32 { return uint32(d&0x00000000000000ff | (d&0x00000ffffff00000)>>12) }

// Resolver maps a root id to its canonical host directory (the helper uses
// the file manager's configured roots).
type Resolver func(id string) (string, bool)

// Engine runs requests against the host filesystem. The zero value is not
// usable; use New.
type Engine struct {
	resolve Resolver
	// chmodFD changes the mode of an O_PATH descriptor (tests may replace it).
	chmodFD func(fd int, mode uint32) error
	// maxEntries is filesperms.MaxEntries unless a test lowers it.
	maxEntries int
}

// New returns an engine over the given roots.
func New(resolve Resolver) *Engine {
	return &Engine{resolve: resolve, chmodFD: chmodPathFD, maxEntries: filesperms.MaxEntries}
}

// chmodPathFD changes the mode of the inode an O_PATH descriptor refers to.
// fchmod does not accept O_PATH descriptors; the /proc/self/fd magic link
// names exactly that inode and is not resolved any further.
func chmodPathFD(fd int, mode uint32) error {
	return syscall.Chmod("/proc/self/fd/"+strconv.Itoa(fd), mode)
}

// Run executes one validated request.
func (e *Engine) Run(r filesperms.Request) filesperms.Result {
	out := filesperms.Result{Version: filesperms.ProtocolVersion}
	if err := filesperms.Validate(r); err != nil {
		out.Error = err.Error()
		return out
	}
	switch r.Action {
	case filesperms.ActionScan, filesperms.ActionApply:
		budget := e.maxEntries
		for _, t := range r.Targets {
			rep := e.target(t, r.Action == filesperms.ActionApply, &budget)
			out.Targets = append(out.Targets, rep)
		}
	case filesperms.ActionDirScan, filesperms.ActionMkdir:
		for _, d := range r.Dirs {
			out.Dirs = append(out.Dirs, e.dir(d, r.Action == filesperms.ActionMkdir))
		}
	}
	return out
}

func newReport(t filesperms.Target) filesperms.TargetReport {
	rel, _ := filesperms.CleanRel(t.Path)
	return filesperms.TargetReport{Root: t.Root, Path: rel, Skipped: map[string]int{}, Groups: []filesperms.Group{}, FailedPaths: []string{}}
}

// openBeneath opens rel below the root directory fd one component at a time
// with O_NOFOLLOW. It returns the parent directory fd (caller closes) and the
// final name; rel "." returns (-1, ".").
func openBeneath(rootFD int, rel string) (int, string, error) {
	if rel == "." {
		return -1, ".", nil
	}
	comps := strings.Split(rel, "/")
	cur, err := syscall.Dup(rootFD)
	if err != nil {
		return -1, "", err
	}
	for _, c := range comps[:len(comps)-1] {
		next, err := syscall.Openat(cur, c, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
		_ = syscall.Close(cur)
		if err != nil {
			return -1, "", err
		}
		cur = next
	}
	return cur, comps[len(comps)-1], nil
}

func openRoot(dir string) (int, error) {
	return syscall.Open(dir, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
}

func refusalFor(err error) string {
	switch {
	case errors.Is(err, syscall.ENOENT):
		return filesperms.RefuseNotFound
	case errors.Is(err, syscall.ELOOP):
		return filesperms.RefuseSymlink
	case errors.Is(err, syscall.ENOTDIR):
		// A component that is a symlink to a directory fails O_DIRECTORY|
		// O_NOFOLLOW with ENOTDIR on Linux; a plain file does too.
		return filesperms.RefuseSymlink
	default:
		return filesperms.RefuseUnreadable
	}
}

func topState(st *syscall.Stat_t) string {
	h := sha256.Sum256([]byte(fmt.Sprintf("%d:%d:%d:%d:%o", st.Dev, st.Ino, st.Uid, st.Gid, st.Mode)))
	return hex.EncodeToString(h[:16])
}

func modeString(m uint32) string { return fmt.Sprintf("%04o", m&0o7777) }

func devString(d uint64) string { return fmt.Sprintf("%d:%d", major(d), minor(d)) }

// target scans or applies one target.
func (e *Engine) target(t filesperms.Target, apply bool, budget *int) filesperms.TargetReport {
	rep := newReport(t)
	rootDir, ok := e.resolve(t.Root)
	if !ok {
		rep.Refused = filesperms.RefuseUnknownRoot
		return rep
	}
	rel := rep.Path
	abs := path.Join(rootDir, rel)
	if why := filesperms.Protected(abs, t.Recursive); why != "" {
		rep.Refused = why
		return rep
	}
	rootFD, err := openRoot(rootDir)
	if err != nil {
		rep.Refused = filesperms.RefuseUnreadable
		return rep
	}
	defer syscall.Close(rootFD)
	parent, name, err := openBeneath(rootFD, rel)
	if err != nil {
		rep.Refused = refusalFor(err)
		return rep
	}
	if parent >= 0 {
		defer syscall.Close(parent)
	}
	var st syscall.Stat_t
	var fd int
	if parent < 0 {
		fd, err = syscall.Dup(rootFD)
		if err == nil {
			err = syscall.Fstat(fd, &st)
		}
	} else {
		if err = lstatAt(parent, name, &st); err == nil {
			fd, err = openEntry(parent, name, &st)
		}
	}
	if err != nil {
		rep.Refused = refusalFor(err)
		return rep
	}
	defer syscall.Close(fd)
	switch st.Mode & syscall.S_IFMT {
	case syscall.S_IFLNK:
		rep.Refused = filesperms.RefuseSymlink
		return rep
	case syscall.S_IFDIR:
		rep.Kind = "directory"
	case syscall.S_IFREG:
		rep.Kind = "file"
		if st.Nlink != 1 {
			rep.Refused = filesperms.RefuseHardlink
			return rep
		}
		if t.Recursive {
			rep.Refused = filesperms.RefuseNotDirectory
			return rep
		}
	default:
		rep.Refused = filesperms.RefuseSpecial
		return rep
	}
	rep.Owner, rep.Mode, rep.State = filesperms.FormatOwner(st.Uid, st.Gid), modeString(st.Mode), topState(&st)
	if apply && t.Expect != rep.State {
		rep.Refused = filesperms.RefuseStale
		return rep
	}
	w := &walker{e: e, t: t, apply: apply, rep: &rep, topDev: st.Dev, budget: budget, rootDir: rootDir}
	// The selected entry itself is always processed (the operator chose it).
	w.entry(fd, &st, rel, "", true)
	if t.Recursive && rep.Kind == "directory" && !w.stop {
		w.walk(fd, rel, 0, "")
	}
	if w.stop && !apply {
		rep.Refused = filesperms.RefuseTooLarge
	}
	if w.stop && apply {
		rep.Partial = true
	}
	if apply && rep.Failed > 0 {
		rep.Partial = true
	}
	return rep
}

// openEntry opens a non-symlink entry: directories for reading (so they can
// be listed and fchmod'ed), everything else as O_PATH. The descriptor's
// device and inode must equal the stat taken just before, or the entry was
// swapped and is refused.
func openEntry(parent int, name string, st *syscall.Stat_t) (int, error) {
	return openStated(parent, name, -1, st)
}

// openStated is openEntry for an entry that statEntry already opened as
// pathFD (or -1): openStated takes ownership of pathFD. A symlink or a
// regular file keeps that O_PATH descriptor, whose stat st already is; a
// directory is reopened for reading and must still be the same inode.
func openStated(parent int, name string, pathFD int, st *syscall.Stat_t) (int, error) {
	if pathFD >= 0 {
		if st.Mode&syscall.S_IFMT != syscall.S_IFDIR {
			return pathFD, nil
		}
		defer syscall.Close(pathFD)
	}
	if st.Mode&syscall.S_IFMT == syscall.S_IFLNK {
		return syscall.Openat(parent, name, oPath|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	}
	flags := oPath | syscall.O_NOFOLLOW | syscall.O_CLOEXEC
	if st.Mode&syscall.S_IFMT == syscall.S_IFDIR {
		flags = syscall.O_RDONLY | syscall.O_DIRECTORY | syscall.O_NOFOLLOW | syscall.O_CLOEXEC
	}
	fd, err := syscall.Openat(parent, name, flags, 0)
	if err != nil {
		return -1, err
	}
	var now syscall.Stat_t
	if err := syscall.Fstat(fd, &now); err != nil || now.Dev != st.Dev || now.Ino != st.Ino {
		_ = syscall.Close(fd)
		return -1, syscall.ESTALE
	}
	*st = now
	return fd, nil
}

type walker struct {
	e       *Engine
	t       filesperms.Target
	apply   bool
	rep     *filesperms.TargetReport
	topDev  uint64
	budget  *int
	stop    bool
	rootDir string
	group   int // index into rep.Groups, -1 when outside a group
}

func (w *walker) want(st *syscall.Stat_t) (uid, gid int, mode uint32, modeSet bool) {
	uid, gid = -1, -1
	if w.t.UID != nil && st.Uid != *w.t.UID {
		uid = int(*w.t.UID)
	}
	if w.t.GID != nil && st.Gid != *w.t.GID {
		gid = int(*w.t.GID)
	}
	cur := uint32(st.Mode) & 0o7777
	switch st.Mode & syscall.S_IFMT {
	case syscall.S_IFDIR:
		if w.t.DirMode != nil {
			mode, modeSet = uint32(*w.t.DirMode), true
		}
	case syscall.S_IFREG:
		if w.t.FileMode != nil {
			mode, modeSet = filesperms.FileModeFor(*w.t.FileMode, cur), true
		}
	}
	if modeSet && mode == cur {
		modeSet = false
	}
	return uid, gid, mode, modeSet
}

func (w *walker) countGroup(change, skipped bool) {
	if w.group < 0 {
		return
	}
	g := &w.rep.Groups[w.group]
	g.Entries++
	if change {
		g.Change++
	}
	if skipped {
		g.Skipped++
	}
}

func (w *walker) skip(reason string) {
	w.rep.Skipped[reason]++
	w.countGroup(false, true)
}

// entry counts one entry and, when applying, changes it through fd.
func (w *walker) entry(fd int, st *syscall.Stat_t, rel, _ string, top bool) {
	if *w.budget <= 0 {
		w.stop = true
		return
	}
	*w.budget--
	w.rep.Entries++
	if st.Mode&syscall.S_IFMT == syscall.S_IFREG {
		// A second name may be outside the authorized tree. Use the
		// descriptor stat, including when the link appeared after planning.
		if st.Nlink != 1 {
			w.skip(filesperms.SkipHardlink)
			return
		}
		w.rep.Bytes += st.Size
	}
	uid, gid, mode, modeSet := w.want(st)
	if uid < 0 && gid < 0 && !modeSet {
		w.rep.Match++
		if !top {
			w.countGroup(false, false)
		}
		return
	}
	w.rep.Change++
	if !top {
		w.countGroup(true, false)
	}
	if !w.apply {
		return
	}
	if err := w.change(fd, st, uid, gid, mode, modeSet); err != nil {
		w.rep.Failed++
		if len(w.rep.FailedPaths) < filesperms.MaxFailures {
			w.rep.FailedPaths = append(w.rep.FailedPaths, rel)
		}
		return
	}
	w.rep.Changed++
}

func (w *walker) change(fd int, st *syscall.Stat_t, uid, gid int, mode uint32, modeSet bool) error {
	if uid >= 0 || gid >= 0 {
		// chown clears set-group-ID on non-directories; the mode is set after.
		if err := syscall.Fchownat(fd, "", uid, gid, atEmptyPath); err != nil {
			return err
		}
		if !modeSet && st.Mode&syscall.S_IFMT == syscall.S_IFREG {
			// Re-apply the old mode bits a chown may have cleared.
			if cur := uint32(st.Mode) & 0o7777; cur&0o6000 != 0 {
				mode, modeSet = cur&^0o4000, true
			}
		}
	}
	if !modeSet {
		return nil
	}
	if st.Mode&syscall.S_IFMT == syscall.S_IFDIR {
		return syscall.Fchmod(fd, mode)
	}
	return w.e.chmodFD(fd, mode)
}

// walk visits the members of the directory dirFD (rel is its selection path).
func (w *walker) walk(dirFD int, rel string, depth int, _ string) {
	if depth >= filesperms.MaxDepth {
		w.skip(filesperms.SkipTooDeep)
		return
	}
	dup, err := syscall.Dup(dirFD)
	if err != nil {
		w.rep.Failed++
		return
	}
	f := os.NewFile(uintptr(dup), "dir")
	defer f.Close()
	for !w.stop {
		names, err := f.Readdirnames(512)
		for _, name := range names {
			if w.stop {
				return
			}
			w.member(dirFD, rel, name, depth)
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				w.rep.Failed++
				w.rep.Partial = true
			}
			return
		}
	}
}

func (w *walker) member(dirFD int, rel, name string, depth int) {
	childRel := name
	if rel != "." {
		childRel = rel + "/" + name
	}
	if depth == 0 {
		w.group = -1
	}
	var st syscall.Stat_t
	pathFD, err := statEntry(dirFD, name, &st)
	if err != nil {
		w.rep.Failed++
		return
	}
	defer func() {
		if pathFD >= 0 {
			_ = syscall.Close(pathFD)
		}
	}()
	isDir := st.Mode&syscall.S_IFMT == syscall.S_IFDIR
	if depth == 0 && isDir && len(w.rep.Groups) < filesperms.MaxGroups {
		w.rep.Groups = append(w.rep.Groups, filesperms.Group{Name: name, Owner: filesperms.FormatOwner(st.Uid, st.Gid)})
		w.group = len(w.rep.Groups) - 1
	}
	switch st.Mode & syscall.S_IFMT {
	case syscall.S_IFLNK:
		*w.budget--
		w.rep.Entries++
		w.skip(filesperms.SkipSymlink)
		return
	case syscall.S_IFDIR, syscall.S_IFREG:
	default:
		*w.budget--
		w.rep.Entries++
		w.skip(filesperms.SkipSpecial)
		return
	}
	if !isDir && w.t.KeepPrivateFiles && (name == ".env" || name == "homecontrol.json") {
		*w.budget--
		w.rep.Entries++
		w.skip(filesperms.SkipPrivateFile)
		return
	}
	if !w.t.IncludeOtherOwners && w.t.UID != nil && st.Uid != 0 && st.Uid != *w.t.UID {
		// Deliberately owned by another non-root UID (for example a
		// database's own user): skipped with its subtree.
		*w.budget--
		w.rep.Entries++
		w.skip(filesperms.SkipOtherOwner)
		return
	}
	if isDir {
		if st.Dev != w.topDev {
			w.rep.MountPoints++
			if !w.t.CrossMounts {
				*w.budget--
				w.rep.Entries++
				w.skip(filesperms.SkipMount)
				return
			}
		}
		if filesperms.Protected(path.Join(w.rootDir, childRel), false) != "" {
			*w.budget--
			w.rep.Entries++
			w.skip(filesperms.SkipProtected)
			return
		}
	}
	fd, err := openStated(dirFD, name, pathFD, &st)
	pathFD = -1 // owned by openStated
	if err != nil {
		*w.budget--
		w.rep.Entries++
		w.rep.Failed++
		if len(w.rep.FailedPaths) < filesperms.MaxFailures {
			w.rep.FailedPaths = append(w.rep.FailedPaths, childRel)
		}
		w.countGroup(false, true)
		return
	}
	defer syscall.Close(fd)
	w.entry(fd, &st, childRel, name, false)
	if isDir && !w.stop {
		g := w.group
		w.walk(fd, childRel, depth+1, name)
		w.group = g
	}
}

// dir scans or creates one planned directory. An existing directory is
// never changed; missing components are created with the planned owner and
// mode, each through its own descriptor, and verified.
func (e *Engine) dir(d filesperms.DirSpec, create bool) filesperms.DirReport {
	rel, _ := filesperms.CleanRel(d.Path)
	rep := filesperms.DirReport{Root: d.Root, Path: rel}
	rootDir, ok := e.resolve(d.Root)
	if !ok {
		rep.Refused = filesperms.RefuseUnknownRoot
		return rep
	}
	if why := filesperms.Protected(path.Join(rootDir, rel), false); why != "" {
		rep.Refused = why
		return rep
	}
	cur, err := openRoot(rootDir)
	if err != nil {
		rep.Refused = filesperms.RefuseUnreadable
		return rep
	}
	defer func() { _ = syscall.Close(cur) }()
	var comps []string
	if rel != "." {
		comps = strings.Split(rel, "/")
	}
	var st syscall.Stat_t
	if err := syscall.Fstat(cur, &st); err != nil {
		rep.Refused = filesperms.RefuseUnreadable
		return rep
	}
	for i, c := range comps {
		var cst syscall.Stat_t
		err := lstatAt(cur, c, &cst)
		if errors.Is(err, syscall.ENOENT) {
			rep.Missing = len(comps) - i
			rep.Device = devString(st.Dev)
			if !create {
				return rep
			}
			return e.create(rep, cur, comps[i:], d)
		}
		if err != nil {
			rep.Refused = filesperms.RefuseUnreadable
			return rep
		}
		switch cst.Mode & syscall.S_IFMT {
		case syscall.S_IFLNK:
			rep.Refused = filesperms.RefuseSymlink
			return rep
		case syscall.S_IFDIR:
		default:
			rep.Refused = filesperms.RefuseNotDirectory
			return rep
		}
		next, err := openEntry(cur, c, &cst)
		if err != nil {
			rep.Refused = refusalFor(err)
			return rep
		}
		_ = syscall.Close(cur)
		cur, st = next, cst
	}
	rep.Exists = true
	rep.Owner, rep.Mode, rep.Device = filesperms.FormatOwner(st.Uid, st.Gid), modeString(st.Mode), devString(st.Dev)
	rep.Matches = st.Uid == d.UID && st.Gid == d.GID && uint32(st.Mode)&0o7777 == uint32(d.Mode)
	rep.Verified = create
	return rep
}

func (e *Engine) create(rep filesperms.DirReport, parent int, comps []string, d filesperms.DirSpec) filesperms.DirReport {
	cur, err := syscall.Dup(parent)
	if err != nil {
		rep.Failed = true
		return rep
	}
	defer func() { _ = syscall.Close(cur) }()
	for _, c := range comps {
		if err := syscall.Mkdirat(cur, c, 0o700); err != nil {
			// Created by someone else since the scan: not ours to change.
			rep.Failed = true
			return rep
		}
		fd, err := syscall.Openat(cur, c, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
		if err != nil {
			rep.Failed = true
			return rep
		}
		rep.Created++
		if err := syscall.Fchown(fd, int(d.UID), int(d.GID)); err != nil {
			_ = syscall.Close(fd)
			rep.Failed = true
			return rep
		}
		if err := syscall.Fchmod(fd, uint32(d.Mode)); err != nil {
			_ = syscall.Close(fd)
			rep.Failed = true
			return rep
		}
		_ = syscall.Close(cur)
		cur = fd
	}
	var st syscall.Stat_t
	if err := syscall.Fstat(cur, &st); err != nil {
		rep.Failed = true
		return rep
	}
	rep.Exists = true
	rep.Owner, rep.Mode, rep.Device = filesperms.FormatOwner(st.Uid, st.Gid), modeString(st.Mode), devString(st.Dev)
	rep.Matches = st.Uid == d.UID && st.Gid == d.GID && uint32(st.Mode)&0o7777 == uint32(d.Mode)
	rep.Verified = rep.Matches
	rep.Failed = !rep.Matches
	return rep
}
