// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package replaceexec

import (
	"strings"
	"testing"

	"homelab-control/backend/internal/replaceplan"
)

func TestValidArgvAcceptsThePlannerCommands(t *testing.T) {
	for _, a := range [][]string{
		{"zpool", "replace", "tank", "vdb", "/dev/disk/by-id/virtio-NEW1"},
		{"zpool", "replace", "tank", "ata-WDC_WD40-OLD", "/dev/disk/by-id/ata-WDC_WD40-NEW"},
		{"mdadm", "/dev/md0", "--add", "/dev/disk/by-id/virtio-NEW1"},
		{"mdadm", "/dev/md127", "--remove", "/dev/vdc"},
		{"mdadm", "/dev/md/data", "--replace", "/dev/sdb", "--with", "/dev/disk/by-id/wwn-0x5000c500a1b2c3d4"},
		{"btrfs", "replace", "start", "-r", "/dev/vdd", "/dev/disk/by-id/virtio-NEW1", "/srv/pool"},
	} {
		if !ValidArgv(a) {
			t.Errorf("refused %q", a)
		}
	}
}

func TestValidArgvRefusesEverythingElse(t *testing.T) {
	for _, a := range [][]string{
		{"zpool", "replace", "-f", "tank", "vdb", "/dev/disk/by-id/x"},
		{"zpool", "replace", "tank", "-f", "/dev/disk/by-id/x"},
		{"zpool", "replace", "tank", "vdb", "/dev/sdb"},
		{"zpool", "destroy", "tank"},
		{"mdadm", "/dev/md0", "--add", "/dev/sdb"},
		{"mdadm", "/dev/md0", "--zero-superblock", "/dev/sdb"},
		{"mdadm", "/dev/sda", "--add", "/dev/disk/by-id/x"},
		{"mdadm", "/dev/md0", "--replace", "/dev/sdb", "--with", "/dev/sdc"},
		{"btrfs", "replace", "start", "-f", "/dev/vdd", "/dev/disk/by-id/x", "/srv"},
		{"btrfs", "replace", "start", "-r", "/dev/vdd", "/dev/disk/by-id/x", "/srv/../etc"},
		{"btrfs", "device", "delete", "/dev/vdd", "/srv"},
		{"mdadm", "/dev/md0", "--add", "/dev/disk/by-id/x;rm"},
		{"mdadm", "/dev/md0", "--add", "/dev/disk/by-id/x y"},
		{"sfdisk", "/dev/disk/by-id/x"},
		{"sh", "-c", "zpool replace tank vdb x"},
		{},
	} {
		if ValidArgv(a) {
			t.Errorf("accepted %q", a)
		}
	}
}

func plan(cmds ...[]string) replaceplan.Report {
	r := replaceplan.Report{OK: true, Old: &replaceplan.Disk{Node: "vdb", Serial: "OLD"}, New: &replaceplan.Disk{Node: "vdx", Serial: "NEW"}}
	r.Steps = append(r.Steps, replaceplan.Step{Kind: "physical", Text: "check labels"})
	for _, c := range cmds {
		r.Steps = append(r.Steps, replaceplan.Step{Kind: "command", Command: c, Destructive: true})
	}
	r.Steps = append(r.Steps, replaceplan.Step{Kind: "verify", Command: []string{"zpool", "status", "tank"}})
	return r
}

func TestCommandsTakeOnlyCommandSteps(t *testing.T) {
	z := []string{"zpool", "replace", "tank", "vdb", "/dev/disk/by-id/virtio-NEW1"}
	got, err := Commands(plan(z))
	if err != nil || len(got) != 1 || strings.Join(got[0], " ") != strings.Join(z, " ") {
		t.Fatalf("%q %v", got, err)
	}
	refused := []replaceplan.Report{
		{OK: false},
		plan([]string{"sfdisk", "--dump", "/dev/disk/by-id/old"}, z),
		plan([]string{"zpool", "replace", "-f", "tank", "vdb", "/dev/disk/by-id/x"}),
		plan(),
	}
	for i, r := range refused {
		if _, err := Commands(r); err == nil {
			t.Errorf("case %d accepted", i)
		}
	}
}

func TestDigestBindsRequestIdentitiesAndCommands(t *testing.T) {
	req := replaceplan.Request{Technology: "zfs", Target: "tank", Member: "vdb", New: "virtio-NEW1"}
	z := [][]string{{"zpool", "replace", "tank", "vdb", "/dev/disk/by-id/virtio-NEW1"}}
	rep := plan(z[0])
	d := Digest(req, rep, z)
	if d != Digest(req, rep, z) {
		t.Fatal("not deterministic")
	}
	other := req
	other.Member = "vdc"
	swapped := plan(z[0])
	swapped.New = &replaceplan.Disk{Node: "vdy", Serial: "OTHER"}
	for name, got := range map[string]string{
		"member":   Digest(other, rep, z),
		"new disk": Digest(req, swapped, z),
		"command":  Digest(req, rep, [][]string{{"zpool", "replace", "tank", "vdb", "/dev/disk/by-id/virtio-OTHER"}}),
	} {
		if got == d {
			t.Errorf("%s change kept the digest", name)
		}
	}
}
