// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package replaceplan

import (
	"os"
	"slices"
	"strings"
	"testing"

	"homelab-control/backend/internal/storageinfo"
	"homelab-control/backend/internal/storagetools"
)

// The tool reports come from the real fixtures of the storage-tools parsers
// (OpenZFS 2.4, mdadm 4.5, btrfs-progs 6.17).
func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("../storagetools/testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func zfsReport(t *testing.T) *storagetools.ZFSReport {
	r, err := storagetools.ParseZFS(fixture(t, "zpool-list-2.4.txt"), fixture(t, "zpool-status-2.4.txt"), fixture(t, "zfs-list-2.4.txt"))
	if err != nil {
		t.Fatal(err)
	}
	return &r
}

func mdReport(t *testing.T, file, dev string) *storagetools.MdReport {
	a, err := storagetools.ParseMdDetail(dev, fixture(t, file))
	if err != nil {
		t.Fatal(err)
	}
	return &storagetools.MdReport{Arrays: []storagetools.MdArray{a}}
}

const gib = 1 << 30

func disk(name, byID, serial string, size uint64) storageinfo.Node {
	n := storageinfo.Node{ID: "disk:" + name, Kind: storageinfo.KindBlock, Name: name, SizeBytes: size, Identifiers: []storageinfo.Identifier{}}
	if serial != "" {
		n.PersistentID = "serial:" + serial
		n.Identifiers = append(n.Identifiers, storageinfo.Identifier{Kind: storageinfo.KindSerial, Value: serial})
	}
	if byID != "" {
		n.Identifiers = append(n.Identifiers, storageinfo.Identifier{Kind: "by-id", Value: byID})
	}
	return n
}

// graph holds the old devices of every fixture and a blank 20 GiB new disk.
func graph() storageinfo.Graph {
	g := storageinfo.Graph{}
	for _, n := range []storageinfo.Node{
		disk("vdb", "virtio-oldvdb", "OLDVDB", 10*gib), disk("vdc", "virtio-oldvdc", "OLDVDC", 10*gib),
		disk("loop2", "", "", 1*gib), disk("loop3", "", "", 1*gib), disk("loop4", "", "", 1*gib),
		disk("loop0", "", "", 1*gib), disk("loop1", "", "", 1*gib),
		disk("vdx", "virtio-newdisk", "NEWDISK", 20*gib),
		disk("vdy", "virtio-small", "SMALL", 1*gib/2),
		disk("vdz", "virtio-used", "USED", 20*gib),
		{ID: "part:vdz1", Kind: "partition", Name: "vdz1", SizeBytes: 20 * gib},
		disk("vdw", "virtio-noid", "", 20*gib),
	} {
		g.Nodes = append(g.Nodes, n)
	}
	g.Edges = append(g.Edges, storageinfo.Edge{From: "disk:vdz", To: "part:vdz1", Kind: "contains"})
	return g
}

func status(r Report, id string) string {
	for _, c := range r.Checks {
		if c.ID == id {
			return c.Status
		}
	}
	return ""
}

func commands(r Report) []string {
	var out []string
	for _, s := range r.Steps {
		if s.Executable {
			out = append(out, "EXECUTABLE")
		}
		if len(s.Command) > 0 {
			out = append(out, strings.Join(s.Command, " "))
		}
	}
	return out
}

func TestZFSMirrorMemberIsAPlannedSwap(t *testing.T) {
	r := Plan(Request{Technology: TechZFS, Target: "tank", Member: "vdb", New: "virtio-newdisk"}, Facts{ZFS: zfsReport(t), Graph: graph()})
	if !r.OK || r.Executes || status(r, "redundancy") != "pass" || status(r, "new-size") != "pass" {
		t.Fatalf("%+v", r)
	}
	got := commands(r)
	if got[0] != "zpool replace tank vdb /dev/disk/by-id/virtio-newdisk" || got[1] != "zpool status tank" {
		t.Fatalf("commands %q", got)
	}
	if r.Old == nil || r.Old.Serial != "OLDVDB" || r.New == nil || r.New.Serial != "NEWDISK" {
		t.Fatalf("identities %+v %+v", r.Old, r.New)
	}
	if !strings.Contains(r.Steps[0].Text, "serial OLDVDB") || !strings.Contains(r.Steps[0].Text, "serial NEWDISK") {
		t.Fatalf("physical step %q", r.Steps[0].Text)
	}
}

func TestZFSRaidzRedundancy(t *testing.T) {
	// raidz1-0 has hcz2 OFFLINE. Replacing hcz2 rebuilds from hcz1 and hcz3.
	r := Plan(Request{Technology: TechZFS, Target: "lab", Member: "/var/tmp/hcz2", New: "virtio-newdisk"}, Facts{ZFS: zfsReport(t), Graph: graph()})
	if status(r, "redundancy") != "pass" {
		t.Fatalf("%+v", r.Checks)
	}
	// Replacing a healthy member while hcz2 is already down leaves nothing to read from.
	r = Plan(Request{Technology: TechZFS, Target: "lab", Member: "/var/tmp/hcz1", New: "virtio-newdisk"}, Facts{ZFS: zfsReport(t), Graph: graph()})
	if r.OK || status(r, "redundancy") != "fail" {
		t.Fatalf("%+v", r.Checks)
	}
	// A cache device is in a group, not a data vdev.
	r = Plan(Request{Technology: TechZFS, Target: "lab", Member: "/var/tmp/hcc1", New: "virtio-newdisk"}, Facts{ZFS: zfsReport(t), Graph: graph()})
	if status(r, "redundancy") != "warn" {
		t.Fatalf("%+v", r.Checks)
	}
}

func TestZFSRefusesDuringAResilver(t *testing.T) {
	rep := zfsReport(t)
	for i := range rep.Pools {
		if rep.Pools[i].Name == "tank" {
			rep.Pools[i].Scan = "resilver in progress since Fri Nov 27 10:00:00 2026"
		}
	}
	r := Plan(Request{Technology: TechZFS, Target: "tank", Member: "vdb", New: "virtio-newdisk"}, Facts{ZFS: rep, Graph: graph()})
	if r.OK || status(r, "rebuild-idle") != "fail" {
		t.Fatalf("%+v", r.Checks)
	}
}

func TestMDFaultyMemberIsRemovedThenAdded(t *testing.T) {
	r := Plan(Request{Technology: TechMD, Target: "/dev/md0", Member: "/dev/loop3", New: "virtio-newdisk"},
		Facts{MD: mdReport(t, "mdadm-detail-raid5-degraded-4.5.txt", "/dev/md0"), Graph: graph()})
	if !r.OK || status(r, "redundancy") != "pass" {
		t.Fatalf("%+v", r.Checks)
	}
	got := commands(r)
	if got[0] != "mdadm /dev/md0 --remove /dev/loop3" || got[1] != "mdadm /dev/md0 --add /dev/disk/by-id/virtio-newdisk" {
		t.Fatalf("commands %q", got)
	}
	// A working member of an already degraded raid5: removing it would lose the array.
	r = Plan(Request{Technology: TechMD, Target: "/dev/md0", Member: "/dev/loop2", New: "virtio-newdisk"},
		Facts{MD: mdReport(t, "mdadm-detail-raid5-degraded-4.5.txt", "/dev/md0"), Graph: graph()})
	if r.OK || status(r, "redundancy") != "fail" {
		t.Fatalf("%+v", r.Checks)
	}
}

func TestMDWorkingMemberIsReplacedHot(t *testing.T) {
	rep := mdReport(t, "mdadm-detail-raid1-clean-4.5.txt", "/dev/md1")
	member := rep.Arrays[0].Members[0].Device
	r := Plan(Request{Technology: TechMD, Target: "/dev/md1", Member: member, New: "virtio-newdisk"}, Facts{MD: rep, Graph: graph()})
	got := commands(r)
	if !r.OK || len(got) < 3 || got[0] != "mdadm /dev/md1 --add /dev/disk/by-id/virtio-newdisk" ||
		got[1] != "mdadm /dev/md1 --replace "+member+" --with /dev/disk/by-id/virtio-newdisk" {
		t.Fatalf("%+v %q", r.Checks, got)
	}
}

func TestMDRefusesWhileRecovering(t *testing.T) {
	rep := mdReport(t, "mdadm-detail-raid5-recovering-4.5.txt", "/dev/md0")
	member := rep.Arrays[0].Members[0].Device
	r := Plan(Request{Technology: TechMD, Target: "/dev/md0", Member: member, New: "virtio-newdisk"}, Facts{MD: rep, Graph: graph()})
	if r.OK || status(r, "rebuild-idle") != "fail" {
		t.Fatalf("%+v", r.Checks)
	}
}

func TestBtrfsRaid1Replace(t *testing.T) {
	_, profiles, err := storagetools.ParseBtrfsUsage(fixture(t, "btrfs-usage-raid1-6.17.txt"))
	if err != nil {
		t.Fatal(err)
	}
	devs, err := storagetools.ParseBtrfsDeviceStats(fixture(t, "btrfs-stats-raid1-6.17.txt"))
	if err != nil {
		t.Fatal(err)
	}
	rep := &storagetools.BtrfsReport{Filesystems: []storagetools.BtrfsFilesystem{{UUID: "f1", Mountpoint: "/srv/pool", Profiles: profiles, Devices: devs}}}
	r := Plan(Request{Technology: TechBtrfs, Target: "f1", Member: "/dev/loop0", New: "virtio-newdisk"}, Facts{Btrfs: rep, Graph: graph()})
	got := commands(r)
	if !r.OK || status(r, "redundancy") != "pass" || got[0] != "btrfs replace start -r /dev/loop0 /dev/disk/by-id/virtio-newdisk /srv/pool" {
		t.Fatalf("%+v %q", r.Checks, got)
	}
	_, single, _ := storagetools.ParseBtrfsUsage(fixture(t, "btrfs-usage-single-6.17.txt"))
	rep.Filesystems[0].Profiles = single
	if r = Plan(Request{Technology: TechBtrfs, Target: "f1", Member: "/dev/loop0", New: "virtio-newdisk"}, Facts{Btrfs: rep, Graph: graph()}); status(r, "redundancy") != "warn" {
		t.Fatalf("single profile %+v", r.Checks)
	}
}

func TestCandidateDiskChecks(t *testing.T) {
	cases := map[string]string{
		"sdb":            "new-identity",
		"virtio-missing": "new-present",
		"virtio-small":   "new-size",
		"virtio-used":    "new-unused",
		"virtio-noid":    "new-identity",
	}
	for name, check := range cases {
		r := Plan(Request{Technology: TechZFS, Target: "tank", Member: "vdb", New: name}, Facts{ZFS: zfsReport(t), Graph: graph()})
		if r.OK || status(r, check) != "fail" {
			t.Errorf("%s: %s=%q %+v", name, check, status(r, check), r.Checks)
		}
		for _, c := range commands(r) {
			if c == "EXECUTABLE" {
				t.Errorf("%s: an executable step", name)
			}
		}
	}
}

func TestUnknownTechnologyAndMissingReport(t *testing.T) {
	if r := Plan(Request{Technology: "lvm", New: "virtio-newdisk"}, Facts{Graph: graph()}); r.OK || status(r, "technology") != "fail" {
		t.Fatalf("%+v", r.Checks)
	}
	if r := Plan(Request{Technology: TechZFS, Target: "tank", Member: "vdb", New: "virtio-newdisk"}, Facts{Graph: graph()}); r.OK || status(r, "report") != "fail" {
		t.Fatalf("%+v", r.Checks)
	}
}

// The plan copies the old disk's whole partition table, so the new disk must
// hold that table: compare it with the old whole disk, not the member.
func TestMDPartitionMemberNeedsRoomForTheCopiedTable(t *testing.T) {
	g := graph()
	g.Nodes = append(g.Nodes,
		disk("vdm", "virtio-oldmd", "OLDMD", 10*gib),
		storageinfo.Node{ID: "part:vdm1", Kind: "partition", Name: "vdm1", SizeBytes: 1 * gib},
		disk("vdn", "virtio-mid", "MID", 2*gib))
	g.Edges = append(g.Edges, storageinfo.Edge{From: "disk:vdm", To: "part:vdm1", Kind: "contains"})
	rep := &storagetools.MdReport{Arrays: []storagetools.MdArray{{
		Device: "/dev/md5", Level: "raid1", State: "clean, degraded", RaidDevices: u(2), Active: u(1),
		Members: []storagetools.MdMember{{State: "faulty", Device: "/dev/vdm1"}},
	}}}
	r := Plan(Request{Technology: TechMD, Target: "/dev/md5", Member: "/dev/vdm1", New: "virtio-mid"}, Facts{MD: rep, Graph: g})
	if r.OK || status(r, "new-size") != "fail" {
		t.Fatalf("a 2 GiB disk cannot take a 10 GiB disk's partition table: %+v", r.Checks)
	}
	// A disk as large as the old one fits, and the steps copy the table.
	r = Plan(Request{Technology: TechMD, Target: "/dev/md5", Member: "/dev/vdm1", New: "virtio-newdisk"}, Facts{MD: rep, Graph: g})
	if !r.OK || status(r, "new-size") != "pass" || !strings.Contains(strings.Join(commands(r), "|"), "sfdisk --dump /dev/disk/by-id/virtio-oldmd") {
		t.Fatalf("%+v %q", r.Checks, commands(r))
	}
}

func u(v uint64) *uint64 { return &v }

// Without a signature probe, no edge or claim does not mean blank: a disk
// with an unmounted filesystem has none either. The plan must not certify it.
func TestCandidateIsNotBlankWithoutASignatureProbe(t *testing.T) {
	g := graph()
	g.Notes = append(g.Notes, storageinfo.NoteSignaturesNotProbed)
	r := Plan(Request{Technology: TechZFS, Target: "tank", Member: "vdb", New: "virtio-newdisk"}, Facts{ZFS: zfsReport(t), Graph: g})
	if r.OK || status(r, "new-unused") != "fail" {
		t.Fatalf("%+v", r.Checks)
	}
}

// The planner must accept the whole-disk nodes the real inventory builds
// (storageinfo.Collect gives them Kind "block"), not only hand-made graphs.
// VM finding 2026-12-01: every plan said "virtio-... is a block, not a whole disk".
func TestPlanAcceptsTheInventorysWholeDiskNodes(t *testing.T) {
	g := storageinfo.Build([]storageinfo.Block{
		{Name: "vdb", DeviceNumber: "252:16", Kind: "block", Serial: "OLDVDB", ByID: []string{"virtio-oldvdb"}, SizeBytes: 10 * gib},
		{Name: "vdc", DeviceNumber: "252:32", Kind: "block", Serial: "OLDVDC", ByID: []string{"virtio-oldvdc"}, SizeBytes: 10 * gib},
		{Name: "vdx", DeviceNumber: "252:48", Kind: "block", Serial: "NEWDISK", ByID: []string{"virtio-newdisk"}, SizeBytes: 20 * gib},
		{Name: "vdz", DeviceNumber: "252:64", Kind: "block", Serial: "USED", ByID: []string{"virtio-used"}, SizeBytes: 20 * gib},
		{Name: "vdz1", DeviceNumber: "252:65", Kind: "partition", Parent: "252:64", SizeBytes: 20 * gib},
	}, nil)
	rep := Plan(Request{Technology: TechZFS, Target: "tank", Member: "vdb", New: "virtio-newdisk"}, Facts{Graph: g, ZFS: zfsReport(t)})
	if status(rep, "new-whole-disk") == "fail" || status(rep, "new-identity") != "pass" || status(rep, "new-size") != "pass" {
		t.Fatalf("%+v", rep.Checks)
	}
	if rep := Plan(Request{Technology: TechZFS, Target: "tank", Member: "vdb", New: "virtio-used"}, Facts{Graph: g, ZFS: zfsReport(t)}); status(rep, "new-unused") != "fail" {
		t.Fatalf("a disk with a partition is not blank: %+v", rep.Checks)
	}
}

// The guided swap names the new disk by the persistent identity the
// inventory shows (serial or WWN); the command still uses its by-id name.
func TestTheNewDiskCanBeNamedByItsPersistentIdentity(t *testing.T) {
	r := Plan(Request{Technology: TechZFS, Target: "tank", Member: "vdb", New: "serial:NEWDISK"}, Facts{ZFS: zfsReport(t), Graph: graph()})
	if !r.OK || r.New == nil || r.New.ByID != "virtio-newdisk" {
		t.Fatalf("%+v %+v", r.Checks, r.New)
	}
	if got := commands(r); !slices.Contains(got, "zpool replace tank vdb /dev/disk/by-id/virtio-newdisk") {
		t.Fatalf("%q", got)
	}
	r = Plan(Request{Technology: TechZFS, Target: "tank", Member: "vdb", New: "serial:NOID"}, Facts{ZFS: zfsReport(t), Graph: func() storageinfo.Graph {
		g := graph()
		g.Nodes = append(g.Nodes, disk("vdv", "", "NOID", 20*gib))
		return g
	}()})
	if r.OK || status(r, "new-identity") != "fail" {
		t.Fatalf("a disk without a by-id name cannot be named in a command: %+v", r.Checks)
	}
}
