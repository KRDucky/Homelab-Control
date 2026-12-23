// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package storageapply

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"homelab-control/backend/internal/safefile"
)

// MountFS is what the mount kinds read and change on the host.
type MountFS interface {
	// Superblock returns the 1024 bytes at offset of byID (zeros past its end).
	Superblock(byID string, offset int64) ([]byte, error)
	ReadFstab() (string, error)
	// WriteFstab replaces the table with text only if it still holds
	// expected, under the lock every Homelab Control fstab writer takes; the
	// old table is copied to FstabBackup (root only). A table changed by
	// anyone since it was read is refused with errFstabChanged.
	WriteFstab(expected, text string) error
	// MountPoint checks path: it reports true when it must be created (its
	// parent exists), false when it is an empty directory that is not a
	// mount point. Every existing directory on the way must be owned by root
	// and writable by no one else. Anything else refuses.
	MountPoint(path string) (create bool, err error)
	MakeDir(path string) error
	RemoveDir(path string) error // only an empty directory
	// MountedAt reports what is mounted at path, if anything. More than one
	// filesystem stacked at path is refused.
	MountedAt(path string) (MountState, bool, error)
	// SpecRdev resolves an fstab source (UUID=, LABEL=, PARTUUID=,
	// PARTLABEL=, /dev/...) to a device number, if it names one now.
	SpecRdev(spec string) (rdev string, ok bool)
	// UUIDHolders lists the device numbers of every block device whose ext4,
	// XFS or Btrfs superblock carries uuid. udev links one of them as
	// /dev/disk/by-uuid, and which one may change at boot.
	UUIDHolders(uuid string) ([]string, error)
}

// MountState is one mountinfo entry: the device number, the filesystem type
// and whether the mount is read-only.
type MountState struct {
	Rdev     string
	FSType   string
	ReadOnly bool
}

var errFstabChanged = refuse(CodeConflict, "/etc/fstab was changed by someone else since it was reviewed")

// trustedOwner owns every directory the mount point lies in. A test sets it
// to its own uid.
var trustedOwner = uint32(0)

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

func (d Disks) WriteFstab(expected, text string) error {
	var want []byte
	if expected != "" {
		want = []byte(expected)
	} else if _, err := os.Lstat(d.path(FstabPath)); err == nil {
		want = []byte{} // an empty table that exists
	}
	err := safefile.Replace(d.path(FstabPath), d.path(FstabBackup), want, []byte(text), maxFstabBytes)
	if errors.Is(err, safefile.ErrChanged) {
		return errFstabChanged
	}
	return err
}

// trustedDir refuses a directory an unprivileged user could replace or fill:
// not owned by root, or writable by group or others.
func (d Disks) trustedDir(path string, fi os.FileInfo) error {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || st.Uid != trustedOwner || fi.Mode().Perm()&0o022 != 0 {
		return refuse(CodePolicy, path+" is not owned by root or is writable by other users, so a mount point under it could be swapped")
	}
	return nil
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
		if i != len(parts)-1 {
			if err := d.trustedDir(cur, fi); err != nil {
				return false, err
			}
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
	names, err := readDirNames(dir, 1)
	switch {
	case len(names) > 0:
		return false, refuse(CodePolicy, path+" is not empty; files there would be hidden by the mount")
	case !errors.Is(err, io.EOF):
		// Only EOF proves the directory empty; a read error does not.
		return false, unreadable("mount point " + path)
	}
	return false, nil
}

func (d Disks) MakeDir(path string) error {
	if !ValidMountPath(path) {
		return errors.New("invalid mount point")
	}
	parent := filepath.Dir(path)
	fi, err := os.Lstat(d.path(parent))
	if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return errors.New("the parent of the mount point is not a plain directory")
	}
	if err := d.trustedDir(parent, fi); err != nil {
		return err
	}
	if err := os.Mkdir(d.path(path), 0o755); err != nil {
		return err
	}
	// The helper's umask is 0077. Set the mode through a descriptor of the
	// directory just made, never through a path that could be swapped.
	f, err := os.OpenFile(d.path(path), os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Chmod(0o755)
}

func (d Disks) RemoveDir(path string) error {
	if !ValidMountPath(path) {
		return errors.New("invalid mount point")
	}
	return syscall.Rmdir(d.path(path))
}

// MountedAt reads mountinfo: field 3 is maj:min, field 5 the mount point
// (octal-escaped, as in fstab), field 6 the per-mount options, and the first
// field after " - " the filesystem type.
func (d Disks) MountedAt(path string) (MountState, bool, error) {
	text, err := readText(d.path("/proc/self/mountinfo"), 1<<22)
	if err != nil {
		return MountState{}, false, unreadable("mounts")
	}
	var found []MountState
	for _, line := range strings.Split(text, "\n") {
		f := strings.Fields(line)
		if len(f) < 6 || unescapeFstab(f[4]) != path {
			continue
		}
		st := MountState{Rdev: f[2], ReadOnly: slices.Contains(strings.Split(f[5], ","), "ro")}
		if r := mountSource(f, d.sourceRdev); r != "" { // Btrfs: field 3 is anonymous (0:n)
			st.Rdev = r
		}
		if i := slices.Index(f, "-"); i > 0 && i+1 < len(f) {
			st.FSType = f[i+1]
		}
		found = append(found, st)
	}
	switch len(found) {
	case 0:
		return MountState{}, false, nil
	case 1:
		return found[0], true, nil
	}
	return MountState{}, false, refuse(CodePolicy, "more than one filesystem is mounted at "+path)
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
func (NoMountFS) WriteFstab(string, string) error          { return errNoMounts }
func (NoMountFS) MountPoint(string) (bool, error)          { return false, errNoMounts }
func (NoMountFS) MakeDir(string) error                     { return errNoMounts }
func (NoMountFS) RemoveDir(string) error                   { return errNoMounts }
func (NoMountFS) MountedAt(string) (MountState, bool, error) {
	return MountState{}, false, errNoMounts
}
func (NoMountFS) SpecRdev(string) (string, bool)       { return "", false }
func (NoMountFS) UUIDHolders(string) ([]string, error) { return nil, errNoMounts }

// readDirNames is dir.Readdirnames, a seam for a test to inject a read error.
var readDirNames = func(dir *os.File, n int) ([]string, error) { return dir.Readdirnames(n) }

// maxBlockDevices bounds the UUID scan.
const maxBlockDevices = 4096

// UUIDHolders checks every block device in /sys/class/block (partitions,
// md, dm and loop devices too) two ways: the UUID udev recorded when it
// probed the device (/run/udev/data, what the by-uuid links are built
// from), and the device's own superblocks, as blkid reads them. The helper's
// sandbox does not let it open every kind of device (loop, md, optical):
// such a device is checked through udev alone. A device of size 0 (no
// medium, an unbound loop) is skipped. Any other read error refuses: a copy
// of the filesystem on it could not be ruled out.
func (d Disks) UUIDHolders(uuid string) ([]string, error) {
	entries, err := os.ReadDir(d.path("/sys/class/block"))
	if err != nil {
		return nil, unreadable("block devices")
	}
	if len(entries) > maxBlockDevices {
		return nil, refuse(CodeUnavailable, "too many block devices to check the filesystem UUID")
	}
	var holders []string
	for _, e := range entries {
		name := e.Name()
		if size, err := d.sysfsUint("/sys/class/block/" + name + "/size"); err != nil || size == 0 {
			continue
		}
		text, err := readText(d.path("/sys/class/block/"+name+"/dev"), 64)
		if err != nil {
			return nil, unreadable("block device " + name)
		}
		rdev := strings.TrimSpace(text)
		if d.udevUUID(rdev, uuid) {
			holders = append(holders, rdev)
			continue
		}
		has, err := d.carriesUUID("/dev/"+strings.ReplaceAll(name, "!", "/"), uuid)
		switch {
		case errors.Is(err, os.ErrPermission), errors.Is(err, os.ErrNotExist):
			// Outside the sandbox's device list, or no node: udev was asked.
		case err != nil:
			return nil, refuse(CodeUnavailable, "/dev/"+name+" could not be read to check that no other device holds the filesystem UUID")
		case has:
			holders = append(holders, rdev)
		}
	}
	return holders, nil
}

// udevUUID reports whether udev's record of the device rdev names uuid as
// its filesystem UUID.
func (d Disks) udevUUID(rdev, uuid string) bool {
	text, err := readText(d.path("/run/udev/data/b"+rdev), 1<<16)
	if err != nil {
		return false
	}
	for _, line := range strings.Split(text, "\n") {
		if v, ok := strings.CutPrefix(line, "E:ID_FS_UUID="); ok && strings.EqualFold(strings.TrimSpace(v), uuid) {
			return true
		}
	}
	return false
}

// carriesUUID reads node's ext4, XFS and Btrfs superblocks and reports
// whether one of them carries uuid.
func (d Disks) carriesUUID(node, uuid string) (bool, error) {
	f, err := os.OpenFile(d.path(node), os.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false, err
	}
	defer f.Close()
	for _, sig := range signatures {
		sb := make([]byte, superblockSize)
		if _, err := f.ReadAt(sb, sig.offset); err != nil && !errors.Is(err, io.EOF) {
			return false, err
		}
		if u, matched, err := sig.read(sb); matched && err == nil && strings.EqualFold(u, uuid) {
			return true, nil
		}
	}
	return false, nil
}
