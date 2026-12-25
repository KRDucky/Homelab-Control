// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package storageapply

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
)

// DeviceFact is the observed state of one by-id path.
type DeviceFact struct {
	BlockDevice bool
	Mounted     bool // the device or one of its partitions is mounted or swap
	HasHolders  bool // the device or one of its partitions has holders or slaves
	// Member names a storage stack whose label is on the device or one of its
	// partitions ("ZFS pool", "LVM physical volume", "md array", "Btrfs"),
	// imported or not. Empty when none was found.
	Member string
	// Signature names a filesystem, encryption header, swap area or
	// partition table on the device itself ("an ext4 filesystem", "a GPT
	// partition table"...). Empty when the first 1 MiB holds none of them.
	Signature string
	Rdev      string
	// Extent is "start size" in 512-byte sectors for a partition, from sysfs;
	// empty for a whole disk. It binds a format plan to the partition's place.
	Extent string
	// Identities are the identityKey keys the whole disk reports about itself
	// in sysfs; Shared maps keys another disk also reports to that disk.
	Identities []string
	Shared     map[string]string
	// Related are the device numbers another program must not have open during
	// the write: a whole disk's partitions, or a partition's disk.
	Related []string
}

// Disks reads devices under Root ("" is the real host; tests use a fixture
// tree with /dev, /proc and /sys).
type Disks struct {
	Root string
}

func (d Disks) path(p string) string {
	if d.Root == "" {
		return p
	}
	return filepath.Join(d.Root, p)
}

type refusal struct {
	code, msg string
}

func (r *refusal) Error() string { return r.msg }

func refuse(code, msg string) error { return &refusal{code: code, msg: msg} }

// RefusalCode returns the refusal code of an error from this package.
func RefusalCode(err error) string {
	var r *refusal
	if errors.As(err, &r) {
		return r.code
	}
	return CodeUnavailable
}

func unreadable(what string) error {
	return refuse(CodeUnavailable, "the disk "+what+" could not be read")
}

// Inspect stats one by-id path and reads mountinfo, swaps and sysfs holders.
// A path that is not a block device gives a zero fact (BlockDevice false).
func (d Disks) Inspect(byID string) (DeviceFact, error) {
	resolved, fi, err := d.resolve(byID)
	if err != nil {
		return DeviceFact{}, err
	}
	if fi.Mode()&os.ModeDevice == 0 || fi.Mode()&os.ModeCharDevice != 0 {
		return DeviceFact{}, nil
	}
	rdev, ok := linuxRdev(fi)
	if !ok {
		return DeviceFact{}, refuse(CodePolicy, "the disk device number could not be read")
	}
	return d.inspectNode(byID, filepath.Base(resolved), rdev)
}

// inspectNode reads the facts of the block device name (device number rdev)
// that byID resolved to. Split from Inspect so a sysfs fixture can drive it.
func (d Disks) inspectNode(byID, name, rdev string) (DeviceFact, error) {
	parts, names, err := d.partitions(name)
	if err != nil {
		return DeviceFact{}, err
	}
	mounted, holders, err := d.busy(rdev, parts)
	if err != nil {
		return DeviceFact{}, err
	}
	member := ""
	for _, n := range append([]string{name}, names...) {
		if member, err = d.member("/dev/" + n); err != nil || member != "" {
			break
		}
	}
	if err != nil {
		return DeviceFact{}, err
	}
	sig, err := d.signature("/dev/"+name, rdev)
	if err != nil {
		return DeviceFact{}, err
	}
	fact := DeviceFact{BlockDevice: true, Mounted: mounted, HasHolders: holders, Member: member, Signature: sig, Rdev: rdev, Related: sortedKeys(parts)}
	// A partition also inherits its disk's state: a whole-disk md member with
	// metadata at the end, or a disk held by multipath, still shows its
	// partitions, which have no holder and no label of their own. Sibling
	// partitions do not count.
	parent, ok, err := d.parentDisk(name)
	if err != nil {
		return DeviceFact{}, err
	}
	// The by-id name says whole disk or partition N; the device it resolves
	// to must be that (a stale -part1 link to partition 2 is refused).
	if err := d.matchesName(byID, name, ok); err != nil {
		return DeviceFact{}, err
	}
	if ok {
		if fact.Extent, err = d.extent(name); err != nil {
			return DeviceFact{}, err
		}
		prdev, err := readText(d.path("/sys/class/block/"+parent+"/dev"), 64)
		if err != nil {
			return DeviceFact{}, unreadable("parent disk")
		}
		fact.Related = []string{strings.TrimSpace(prdev)}
		pm, ph, err := d.busy(strings.TrimSpace(prdev), nil)
		if err != nil {
			return DeviceFact{}, err
		}
		fact.Mounted, fact.HasHolders = fact.Mounted || pm, fact.HasHolders || ph
		if fact.Member == "" {
			if fact.Member, err = d.member("/dev/" + parent); err != nil {
				return DeviceFact{}, err
			}
		}
	}
	disk := name
	if ok {
		disk = parent
	}
	if fact.Identities, err = d.diskIdentities(disk); err != nil {
		return DeviceFact{}, err
	}
	if fact.Shared, err = d.otherIdentities(disk); err != nil {
		return DeviceFact{}, err
	}
	return fact, nil
}

// matchesName checks that name is what byID says it is: a whole disk for a
// name without -partN, partition N for one with it.
func (d Disks) matchesName(byID, name string, isPart bool) error {
	m := PartSuffix.FindStringSubmatch(byID)
	switch {
	case m == nil && anyPartSuffix.MatchString(byID):
		// -part0 or -part01 is no name udev builds; never read it as a disk.
		return refuse(CodeConflict, "the by-id path ends in a partition suffix udev does not build; nothing was written")
	case m == nil && isPart:
		return refuse(CodeConflict, "the by-id path names a whole disk but resolves to a partition; nothing was written")
	case m == nil:
		return nil
	case !isPart:
		return refuse(CodeConflict, "the by-id path names partition "+m[1]+" but resolves to a whole disk; nothing was written")
	}
	n, err := readText(d.path("/sys/class/block/"+name+"/partition"), 16)
	if err != nil {
		return unreadable("partition number")
	}
	if strings.TrimSpace(n) != m[1] {
		return refuse(CodeConflict, "the by-id path names partition "+m[1]+" but resolves to partition "+strings.TrimSpace(n)+"; nothing was written")
	}
	return nil
}

// parentDisk names the disk of a partition (ok false for a whole disk). The
// sysfs class entry of a partition links into its disk's directory.
func (d Disks) parentDisk(name string) (string, bool, error) {
	if _, err := os.Stat(d.path("/sys/class/block/" + name + "/partition")); err != nil {
		return "", false, nil
	}
	link, err := os.Readlink(d.path("/sys/class/block/" + name))
	if err != nil {
		return "", false, unreadable("parent disk")
	}
	parent := filepath.Base(filepath.Dir(link))
	if !partitionEntry(parent, name) || refusedKernelDisk(parent) {
		return "", false, unreadable("parent disk")
	}
	return parent, true, nil
}

func (d Disks) extent(name string) (string, error) {
	start, err := d.sysfsUint("/sys/class/block/" + name + "/start")
	if err != nil {
		return "", unreadable("partition extent")
	}
	size, err := d.sysfsUint("/sys/class/block/" + name + "/size")
	if err != nil {
		return "", unreadable("partition extent")
	}
	return strconv.FormatUint(start, 10) + " " + strconv.FormatUint(size, 10), nil
}

// resolve follows the by-id symlink once, to one node directly under /dev.
func (d Disks) resolve(byID string) (string, os.FileInfo, error) {
	start := d.path(byID)
	fi, err := os.Lstat(start)
	if err != nil {
		return "", nil, refuse(CodeUnavailable, "the disk is not visible")
	}
	target := start
	if fi.Mode()&os.ModeSymlink != 0 {
		link, err := os.Readlink(start)
		if err != nil {
			return "", nil, refuse(CodeUnavailable, "the disk symlink could not be read")
		}
		if filepath.IsAbs(link) {
			target = d.path(link)
		} else {
			target = filepath.Join(filepath.Dir(start), link)
		}
		target = filepath.Clean(target)
		fi, err = os.Lstat(target)
		if err != nil {
			return "", nil, refuse(CodeUnavailable, "the disk is not visible")
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return "", nil, refuse(CodePolicy, "the by-id path is not a single symlink to a block device")
		}
	}
	rel, err := filepath.Rel(filepath.Clean(d.path("/dev")), target)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") || strings.Contains(rel, string(filepath.Separator)) {
		return "", nil, refuse(CodePolicy, "the disk does not resolve to one node under /dev")
	}
	if refusedKernelDisk(rel) {
		return "", nil, refuse(CodePolicy, "mapper, md, loop, zvol and device-mapper nodes are not targets")
	}
	return target, fi, nil
}

func refusedKernelDisk(name string) bool {
	return strings.HasPrefix(name, "dm-") || strings.HasPrefix(name, "md") || strings.HasPrefix(name, "loop") ||
		strings.HasPrefix(name, "zd") || strings.HasPrefix(name, "sr") || strings.Contains(name, ".")
}

func linuxRdev(fi os.FileInfo) (string, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || st == nil {
		return "", false
	}
	dev := uint64(st.Rdev)
	maj := (dev >> 8 & 0xfff) | (dev >> 32 & 0xfffff000)
	mn := (dev & 0xff) | (dev >> 12 & 0xffffff00)
	if maj < 1 {
		return "", false
	}
	return strconv.FormatUint(maj, 10) + ":" + strconv.FormatUint(mn, 10), true
}

func (d Disks) busy(rdev string, parts map[string]bool) (mounted, holders bool, err error) {
	mountinfo, err := readText(d.path("/proc/self/mountinfo"), 1<<20)
	if err != nil {
		return false, false, unreadable("mounts")
	}
	swaps, err := readText(d.path("/proc/swaps"), 1<<20)
	if err != nil {
		return false, false, unreadable("swap")
	}
	if mountBusy(mountinfo, rdev, parts, d.sourceRdev) {
		mounted = true
	}
	swapBusy, err := d.swapBusy(swaps, rdev, parts)
	if err != nil {
		return false, false, err
	}
	mounted = mounted || swapBusy
	for _, r := range append([]string{rdev}, sortedKeys(parts)...) {
		h, err := d.hasHolders(r)
		if err != nil {
			return false, false, err
		}
		holders = holders || h
	}
	return mounted, holders, nil
}

// mountBusy is true when a mountinfo line names self or one of parts, either
// as its device number (field 3) or as its mount source: Btrfs reports an
// anonymous device number in field 3, so its disk is found only by the source.
func mountBusy(mountinfo, self string, parts map[string]bool, source func(string) string) bool {
	for _, line := range strings.Split(mountinfo, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		if fields[2] == self || parts[fields[2]] {
			return true
		}
		if r := mountSource(fields, source); r != "" && (r == self || parts[r]) {
			return true
		}
	}
	return false
}

// mountSource is the device number of a Btrfs mount's source (the second
// field after the "-" separator, a /dev path), or "". Only a Btrfs line with
// an anonymous device number (major 0) is resolved this way: every other
// filesystem names its block device in field 3, and that number is
// authoritative, whatever its source path leads to now.
func mountSource(fields []string, source func(string) string) string {
	if len(fields) < 3 || !strings.HasPrefix(fields[2], "0:") || source == nil {
		return ""
	}
	for i, f := range fields {
		if f == "-" && i+2 < len(fields) && fields[i+1] == "btrfs" && strings.HasPrefix(fields[i+2], "/dev/") {
			return source(unescapeFstab(fields[i+2]))
		}
	}
	return ""
}

// sourceRdev returns the block device number a /dev path leads to, or "".
func (d Disks) sourceRdev(path string) string {
	r, ok, err := rdevOf(d.path(path))
	if err != nil || !ok {
		return ""
	}
	return r
}

func (d Disks) swapBusy(body, self string, parts map[string]bool) (bool, error) {
	for i, line := range strings.Split(body, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || (i == 0 && fields[0] == "Filename") {
			continue
		}
		name := fields[0]
		if name == self || parts[name] {
			return true, nil
		}
		if strings.Contains(name, ":") && !strings.Contains(name, "/") {
			continue
		}
		p := name
		if filepath.IsAbs(name) {
			p = d.path(name)
		}
		fi, err := os.Lstat(p)
		if err != nil {
			return false, unreadable("swap")
		}
		if r, ok := linuxRdev(fi); ok && (r == self || parts[r]) {
			return true, nil
		}
	}
	return false, nil
}

// partitions lists the device numbers and kernel names of a disk's
// partitions. Partition entries on sysfs are directories or symlinks; both are
// read.
func (d Disks) partitions(name string) (map[string]bool, []string, error) {
	dir := d.path("/sys/block/" + name)
	entries, err := os.ReadDir(dir)
	if err != nil {
		// A partition has no /sys/block entry of its own.
		if _, perr := os.Stat(d.path("/sys/class/block/" + name + "/partition")); perr == nil {
			return map[string]bool{}, nil, nil
		}
		return nil, nil, unreadable("partitions")
	}
	out := map[string]bool{}
	var names []string
	for _, e := range entries {
		if !partitionEntry(name, e.Name()) {
			continue
		}
		if !e.IsDir() && e.Type()&os.ModeSymlink == 0 {
			return nil, nil, unreadable("partitions")
		}
		b, err := readText(filepath.Join(dir, e.Name(), "dev"), 64)
		if err != nil {
			return nil, nil, unreadable("partitions")
		}
		r := strings.TrimSpace(b)
		if r == "" || strings.ContainsAny(r, "\n/") || len(out) >= 256 {
			return nil, nil, unreadable("partitions")
		}
		out[r] = true
		names = append(names, e.Name())
	}
	return out, names, nil
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func partitionEntry(disk, entry string) bool {
	rest, ok := strings.CutPrefix(entry, disk)
	if !ok {
		return false
	}
	rest = strings.TrimPrefix(rest, "p")
	if rest == "" {
		return false
	}
	for _, c := range rest {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// hasHolders reads holders and slaves. A partition has a holders directory
// but no slaves directory, so only a missing holders directory is an error.
func (d Disks) hasHolders(rdev string) (bool, error) {
	for _, sub := range []string{"holders", "slaves"} {
		entries, err := os.ReadDir(d.path("/sys/dev/block/" + rdev + "/" + sub))
		if sub == "slaves" && errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, unreadable(sub)
		}
		if len(entries) > 0 {
			return true, nil
		}
	}
	return false, nil
}

var rdevRE = regexp.MustCompile(`^[0-9]+:[0-9]+$`)

// Geometry reads the logical block size and the size in bytes of a disk.
func (d Disks) Geometry(rdev string) (sector, bytes uint64, err error) {
	if !rdevRE.MatchString(rdev) {
		return 0, 0, refuse(CodePolicy, "the disk device number could not be read")
	}
	sector, err = d.sysfsUint("/sys/dev/block/" + rdev + "/queue/logical_block_size")
	if err != nil {
		return 0, 0, unreadable("logical block size")
	}
	sectors, err := d.sysfsUint("/sys/dev/block/" + rdev + "/size")
	if err != nil {
		return 0, 0, unreadable("size")
	}
	if sectors > (^uint64(0))/512 {
		return 0, 0, refuse(CodePolicy, "the disk size is not usable")
	}
	return sector, sectors * 512, nil
}

func (d Disks) sysfsUint(rel string) (uint64, error) {
	s, err := readText(d.path(rel), 64)
	if err != nil {
		return 0, err
	}
	s = strings.TrimSpace(s)
	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("not a number")
	}
	return n, nil
}

// readText reads a small regular file without following a final symlink.
func readText(path string, limit int64) (string, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("%s: not a regular file", path)
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return "", err
	}
	if int64(len(b)) > limit {
		return "", fmt.Errorf("%s: larger than %d bytes", path, limit)
	}
	return string(b), nil
}
