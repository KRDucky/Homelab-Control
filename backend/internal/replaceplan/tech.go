// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package replaceplan

import (
	"strings"

	"homelab-control/backend/internal/storageinfo"
	"homelab-control/backend/internal/storagetools"
)

const byIDDir = "/dev/disk/by-id/"

// zfs plans `zpool replace <pool> <member> <new>`. ZFS resilvers onto the new
// disk from the old one if it still reads, otherwise from the vdev's
// redundancy; a single-disk vdev with a failed disk has none.
func (p *planner) zfs(req Request, rep *storagetools.ZFSReport, nw *storageinfo.Node) {
	if rep == nil {
		p.check("report", "fail", "no zpool status report is available")
		return
	}
	var pool *storagetools.ZFSPool
	for i := range rep.Pools {
		if rep.Pools[i].Name == req.Target {
			pool = &rep.Pools[i]
		}
	}
	if pool == nil {
		p.check("target", "fail", "no pool named %q", req.Target)
		return
	}
	p.check("target", "pass", "pool %s is %s", pool.Name, pool.Health)
	if strings.Contains(pool.Scan, "resilver in progress") {
		p.check("rebuild-idle", "fail", "a resilver is already running (%s); wait for it to finish", pool.Scan)
	} else {
		p.check("rebuild-idle", "pass", "no resilver is running")
	}
	idx := -1
	for i, v := range pool.Vdevs {
		if !v.Group && v.Depth > 0 && v.Name == req.Member {
			idx = i
		}
	}
	if idx < 0 {
		p.check("member", "fail", "pool %s has no device %q", pool.Name, req.Member)
		return
	}
	m := pool.Vdevs[idx]
	p.check("member", "pass", "%s is %s in pool %s", m.Name, m.State, pool.Name)
	// The parent is the nearest earlier row one level up.
	parent := storagetools.ZFSVdev{}
	for i := idx - 1; i >= 0; i-- {
		if pool.Vdevs[i].Depth < m.Depth {
			parent = pool.Vdevs[i]
			break
		}
	}
	healthy := m.State == "ONLINE"
	redundant := strings.HasPrefix(parent.Name, "mirror") || strings.HasPrefix(parent.Name, "raidz") || strings.HasPrefix(parent.Name, "draid")
	switch {
	case parent.Group:
		p.check("redundancy", "warn", "%s is in the %s group; replacing it does not rebuild pool data", m.Name, parent.Name)
	case redundant:
		down := 0
		for i := idx - 1; i >= 0 && pool.Vdevs[i].Depth == m.Depth; i-- {
			down += zfsDown(pool.Vdevs[i])
		}
		for i := idx + 1; i < len(pool.Vdevs) && pool.Vdevs[i].Depth == m.Depth; i++ {
			down += zfsDown(pool.Vdevs[i])
		}
		tolerate := zfsParity(parent.Name)
		if down >= tolerate {
			p.check("redundancy", "fail", "%s (%s) has %d other device(s) not ONLINE and tolerates %d; a rebuild would have nothing to read from", parent.Name, parent.State, down, tolerate)
		} else {
			p.check("redundancy", "pass", "%s (%s) can rebuild %s from its other devices", parent.Name, parent.State, m.Name)
		}
	case healthy:
		p.check("redundancy", "warn", "%s is a single-disk vdev; zpool replace copies it while it still reads, with no redundancy if it fails during the copy", m.Name)
	default:
		p.check("redundancy", "fail", "%s is a single-disk vdev and is %s; its data has no second copy in the pool", m.Name, m.State)
	}
	if healthy {
		p.rep.Notes = append(p.rep.Notes, m.Name+" is ONLINE: this is a planned swap. Keep it connected until the resilver has finished.")
	}
	member, oldWhole := p.oldDisk(m.Name)
	if oldWhole != nil {
		p.rep.Old = p.disk(oldWhole)
	}
	p.size(member, nw)
	p.physical(p.rep.Old, p.rep.New)
	newPath := byIDDir + req.New
	p.step("command", "Replace the device. ZFS writes a new label on the new disk and starts the resilver.", true, "zpool", "replace", pool.Name, m.Name, newPath)
	p.step("verify", "Follow the resilver until zpool status no longer reports it in progress and the pool is ONLINE.", false, "zpool", "status", pool.Name)
	p.step("verify", "When it is done, a scrub checks every block against its checksum.", false, "zpool", "scrub", pool.Name)
}

func zfsDown(v storagetools.ZFSVdev) int {
	if v.State == "ONLINE" || v.State == "" {
		return 0
	}
	return 1
}

// zfsParity is how many devices of a top-level vdev may be missing.
func zfsParity(name string) int {
	switch {
	case strings.HasPrefix(name, "raidz3"), strings.HasPrefix(name, "draid3"):
		return 3
	case strings.HasPrefix(name, "raidz2"), strings.HasPrefix(name, "draid2"):
		return 2
	default: // mirror (n-way: at least 1), raidz1, draid1
		return 1
	}
}

// md plans the mdadm replacement. A working member is replaced hot
// (--add, then --replace --with); a faulty one is removed, then the new
// device is added and rebuilt from the array's redundancy.
func (p *planner) md(req Request, rep *storagetools.MdReport, nw *storageinfo.Node) {
	if rep == nil {
		p.check("report", "fail", "no mdadm --detail report is available")
		return
	}
	var arr *storagetools.MdArray
	for i := range rep.Arrays {
		if rep.Arrays[i].Device == req.Target {
			arr = &rep.Arrays[i]
		}
	}
	if arr == nil {
		p.check("target", "fail", "no array %q", req.Target)
		return
	}
	p.check("target", "pass", "%s is %s, state %q", arr.Device, arr.Level, arr.State)
	if arr.Progress != "" {
		p.check("rebuild-idle", "fail", "the array is busy (%s); wait for it to finish", arr.Progress)
	} else {
		p.check("rebuild-idle", "pass", "no rebuild, resync or reshape is running")
	}
	var mem *storagetools.MdMember
	for i := range arr.Members {
		if arr.Members[i].Device == req.Member {
			mem = &arr.Members[i]
		}
	}
	if mem == nil {
		p.check("member", "fail", "%s has no member %q", arr.Device, req.Member)
		return
	}
	faulty := strings.Contains(mem.State, "faulty")
	p.check("member", "pass", "%s is %q in %s", mem.Device, mem.State, arr.Device)
	tolerate := mdTolerance(arr.Level, arr.RaidDevices)
	failed := uint64(0)
	if arr.RaidDevices != nil && arr.Active != nil && *arr.RaidDevices > *arr.Active {
		failed = *arr.RaidDevices - *arr.Active
	}
	switch {
	case tolerate == 0:
		p.check("redundancy", "fail", "%s has no redundancy; a member cannot be rebuilt", arr.Level)
	case faulty && failed > uint64(tolerate):
		p.check("redundancy", "fail", "%d members are missing and %s tolerates %d; the array cannot rebuild", failed, arr.Level, tolerate)
	case !faulty && failed >= uint64(tolerate):
		p.check("redundancy", "fail", "%d member(s) are already missing and %s tolerates %d; fix those first", failed, arr.Level, tolerate)
	default:
		p.check("redundancy", "pass", "%s can rebuild this member (%d missing, tolerates %d)", arr.Level, failed, tolerate)
	}
	member, oldWhole := p.oldDisk(mem.Device)
	if oldWhole != nil {
		p.rep.Old = p.disk(oldWhole)
	}
	newDev := byIDDir + req.New
	p.physical(p.rep.Old, p.rep.New)
	if member != nil && member.Kind == "partition" && oldWhole != nil && p.rep.Old != nil && p.rep.Old.ByID != "" {
		part := partNumber(member.Name)
		newDev = byIDDir + req.New + "-part" + part
		p.check("layout", "pass", "the member is partition %s of %s; the new disk gets the same partition table", part, oldWhole.Name)
		// The whole table is copied, so the new disk must hold the old disk, not only the member.
		p.size(oldWhole, nw)
		p.step("command", "Save the old disk's partition table (read-only).", false, "sfdisk", "--dump", byIDDir+p.rep.Old.ByID)
		p.step("command", "Write that table to the new disk (give the saved dump on standard input). The new disk's own table is replaced.", true, "sfdisk", byIDDir+req.New)
	} else {
		p.size(member, nw)
	}
	if faulty {
		p.step("command", "Remove the faulty member from the array.", false, "mdadm", arr.Device, "--remove", mem.Device)
		p.step("command", "Add the new device; mdadm rebuilds onto it.", true, "mdadm", arr.Device, "--add", newDev)
	} else {
		p.step("command", "Add the new device as a spare.", true, "mdadm", arr.Device, "--add", newDev)
		p.step("command", "Copy the member onto the spare while it keeps working, then mark the old one faulty.", true, "mdadm", arr.Device, "--replace", mem.Device, "--with", newDev)
		p.step("command", "After the copy, remove the old member.", false, "mdadm", arr.Device, "--remove", mem.Device)
	}
	p.step("verify", "Follow the rebuild until mdadm reports the array clean with no rebuild status.", false, "mdadm", "--detail", arr.Device)
	p.rep.Notes = append(p.rep.Notes, "If mdadm.conf or the initramfs lists members by device name, update them after the rebuild (mdadm --detail --scan).")
}

// mdTolerance is how many members a level can lose.
func mdTolerance(level string, devices *uint64) int {
	switch level {
	case "raid1":
		if devices != nil && *devices > 1 {
			return int(*devices) - 1
		}
		return 1
	case "raid4", "raid5":
		return 1
	case "raid6":
		return 2
	case "raid10":
		return 1 // at least one; more only if they are in different mirrors
	default: // raid0, linear
		return 0
	}
}

func partNumber(name string) string {
	i := len(name)
	for i > 0 && name[i-1] >= '0' && name[i-1] <= '9' {
		i--
	}
	return name[i:]
}

// btrfs plans `btrfs replace start <old> <new> <mount>`. It reads from the old
// device while it is readable and otherwise from the profile's other copy.
func (p *planner) btrfs(req Request, rep *storagetools.BtrfsReport, nw *storageinfo.Node) {
	if rep == nil {
		p.check("report", "fail", "no btrfs report is available")
		return
	}
	var fs *storagetools.BtrfsFilesystem
	for i := range rep.Filesystems {
		if rep.Filesystems[i].UUID == req.Target {
			fs = &rep.Filesystems[i]
		}
	}
	if fs == nil {
		p.check("target", "fail", "no mounted Btrfs filesystem with UUID %q", req.Target)
		return
	}
	p.check("target", "pass", "Btrfs %s is mounted at %s", fs.UUID, fs.Mountpoint)
	var dev *storagetools.BtrfsDevice
	for i := range fs.Devices {
		if fs.Devices[i].Path == req.Member {
			dev = &fs.Devices[i]
		}
	}
	if dev == nil {
		p.check("member", "fail", "the filesystem has no device %q (a missing device has no path; replace it by devid with btrfs replace start <devid>)", req.Member)
		return
	}
	errs := uint64(0)
	for _, c := range []*uint64{dev.ReadIOErrs, dev.WriteIOErrs, dev.FlushIOErrs, dev.CorruptionErrs, dev.GenerationErrs} {
		if c != nil {
			errs += *c
		}
	}
	p.check("member", "pass", "%s has %d recorded errors", dev.Path, errs)
	var weak []string
	for _, pr := range fs.Profiles {
		switch strings.ToLower(pr.Profile) {
		case "single", "raid0", "dup":
			if pr.Type == "Data" || pr.Type == "Metadata" {
				weak = append(weak, pr.Type+","+pr.Profile)
			}
		}
	}
	if len(weak) > 0 {
		p.check("redundancy", "warn", "%s keep(s) one copy across devices; btrfs replace must read every block from %s itself", strings.Join(weak, " and "), dev.Path)
	} else {
		p.check("redundancy", "pass", "data and metadata have a second copy on another device")
	}
	member, oldWhole := p.oldDisk(dev.Path)
	if oldWhole != nil {
		p.rep.Old = p.disk(oldWhole)
	}
	p.size(member, nw)
	p.physical(p.rep.Old, p.rep.New)
	p.step("command", "Start the replace. -r reads from other copies where they exist, so a failing source is read as little as possible.", true,
		"btrfs", "replace", "start", "-r", dev.Path, byIDDir+req.New, fs.Mountpoint)
	p.step("verify", "Follow the replace until it reports finished.", false, "btrfs", "replace", "status", "-1", fs.Mountpoint)
	p.step("verify", "Then check the device error counters and run a scrub.", false, "btrfs", "scrub", "start", "-B", fs.Mountpoint)
	p.rep.Notes = append(p.rep.Notes, "A larger new disk is used at the old size until resized: btrfs filesystem resize <devid>:max "+fs.Mountpoint+" (devid from btrfs filesystem show).")
}
