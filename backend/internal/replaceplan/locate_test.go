// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package replaceplan

import (
	"reflect"
	"testing"

	"homelab-control/backend/internal/storageinfo"
	"homelab-control/backend/internal/storagetools"
)

// The guided swap starts from the failing drive. Locate names every pool,
// array or filesystem the drive or one of its partitions serves, exactly as
// the planner needs it, so the user types no pool or member names.
func TestLocateFindsTheDisksMemberships(t *testing.T) {
	g := storageinfo.Build([]storageinfo.Block{
		{Name: "vdb", DeviceNumber: "252:16", Kind: storageinfo.KindBlock, Serial: "OLDVDB", ByID: []string{"virtio-OLDVDB"}},
		{Name: "loop3", DeviceNumber: "7:3", Kind: storageinfo.KindBlock},
		{Name: "loop0", DeviceNumber: "7:0", Kind: storageinfo.KindBlock},
		{Name: "sdq", DeviceNumber: "65:0", Kind: storageinfo.KindBlock, Serial: "PARTED"},
		{Name: "sdq1", DeviceNumber: "65:1", Kind: "partition", Parent: "65:0", ByID: []string{"ata-PARTED-part1"}},
		{Name: "vdz", DeviceNumber: "252:96", Kind: storageinfo.KindBlock, Serial: "UNUSED"},
	}, nil)
	_, profiles, _ := storagetools.ParseBtrfsUsage(fixture(t, "btrfs-usage-raid1-6.17.txt"))
	devs, _ := storagetools.ParseBtrfsDeviceStats(fixture(t, "btrfs-stats-raid1-6.17.txt"))
	zfs := zfsReport(t)
	zfs.Pools = append(zfs.Pools, storagetools.ZFSPool{Name: "deep", Vdevs: []storagetools.ZFSVdev{
		{Name: "deep", Depth: 0}, {Name: "mirror-0", Depth: 1}, {Name: "ata-PARTED-part1", Depth: 2, State: "ONLINE"}}})
	f := Facts{Graph: g, ZFS: zfs,
		MD:    mdReport(t, "mdadm-detail-raid5-degraded-4.5.txt", "/dev/md0"),
		Btrfs: &storagetools.BtrfsReport{Filesystems: []storagetools.BtrfsFilesystem{{UUID: "f1", Mountpoint: "/srv/pool", Profiles: profiles, Devices: devs}}}}

	for disk, want := range map[string][]Membership{
		"vdb":   {{Technology: TechZFS, Target: "tank", Member: "vdb", State: "ONLINE"}},
		"loop3": {{Technology: TechMD, Target: "/dev/md0", Member: "/dev/loop3", State: "faulty"}},
		"loop0": {{Technology: TechBtrfs, Target: "f1", Member: "/dev/loop0"}},
		"sdq":   {{Technology: TechZFS, Target: "deep", Member: "ata-PARTED-part1", State: "ONLINE"}},
		"vdz":   nil,
		"nope":  nil,
	} {
		if got := Locate(disk, f); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %+v want %+v", disk, got, want)
		}
	}
}
