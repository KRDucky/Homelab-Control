// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package replaceplan

import (
	"slices"
	"strings"
	"testing"

	"homelab-control/backend/internal/storageinfo"
)

// HC-016 F-4/F-5: every assignable tier names the new disk, in any spelling
// the write operations accept, and the check names the disk by its serial.
func TestTheNewDiskCanBeNamedByEveryAssignableTier(t *testing.T) {
	g := graph()
	nvme := disk("nvme1n1", "nvme-uuid.12345678-1234-1234-1234-123456789abc", "", 20*gib)
	nvme.PersistentID = "nvme-uuid:uuid.12345678-1234-1234-1234-123456789abc"
	nvme.Identifiers = append(nvme.Identifiers, storageinfo.Identifier{Kind: storageinfo.KindControllerSerial, Value: "S6NVME0001"})
	wwn := disk("sdq", "wwn-0x5000cca252c8d2a1", "ZL0WWN01", 20*gib)
	wwn.PersistentID = "wwn:naa.5000cca252c8d2a1"
	g.Nodes = append(g.Nodes, nvme, wwn)
	for _, c := range []struct{ name, byID, serial string }{
		{"nvme-uuid:uuid.12345678-1234-1234-1234-123456789abc", "nvme-uuid.12345678-1234-1234-1234-123456789abc", "S6NVME0001"},
		{"nvme-uuid:12345678-1234-1234-1234-123456789ABC", "nvme-uuid.12345678-1234-1234-1234-123456789abc", "S6NVME0001"},
		{"wwn:naa.5000cca252c8d2a1", "wwn-0x5000cca252c8d2a1", "ZL0WWN01"},
		{"wwn:0x5000CCA252C8D2A1", "wwn-0x5000cca252c8d2a1", "ZL0WWN01"},
	} {
		r := Plan(Request{Technology: TechZFS, Target: "tank", Member: "vdb", New: c.name}, Facts{ZFS: zfsReport(t), Graph: g})
		if !r.OK || r.New == nil || r.New.ByID != c.byID {
			t.Fatalf("%s: %+v %+v", c.name, r.Checks, r.New)
		}
		if got := commands(r); !slices.Contains(got, "zpool replace tank vdb /dev/disk/by-id/"+c.byID) {
			t.Fatalf("%s: %q", c.name, got)
		}
		// A controller serial no other disk shares confirms the replacement;
		// Serial stays the device's own.
		if r.New.ConfirmWith != c.serial || (strings.HasPrefix(c.name, "nvme-uuid:") && (r.New.Serial != "" || r.New.ControllerSerial != "S6NVME0001")) {
			t.Fatalf("%s: %+v", c.name, r.New)
		}
		if status(r, "new-serial") != "" {
			t.Fatalf("%s: new-serial check %q", c.name, status(r, "new-serial"))
		}
		for _, chk := range r.Checks {
			if chk.ID == "new-identity" && (!strings.Contains(chk.Detail, c.serial) || strings.Contains(chk.Detail, "wwn:") || strings.Contains(chk.Detail, "nvme-uuid:")) {
				t.Fatalf("%s: the check must name the disk by its serial: %q", c.name, chk.Detail)
			}
		}
	}
}

// A controller serial shared by two namespaces cannot tell them apart: the
// plan warns and nothing confirms the replacement.
func TestASharedControllerSerialDoesNotConfirm(t *testing.T) {
	g := graph()
	for _, n := range []string{"nvme1n1", "nvme1n2"} {
		ns := disk(n, "nvme-uuid.12345678-1234-1234-1234-12345678900"+n[len(n)-1:], "", 20*gib)
		ns.PersistentID = "nvme-uuid:uuid.12345678-1234-1234-1234-12345678900" + n[len(n)-1:]
		ns.Identifiers = append(ns.Identifiers, storageinfo.Identifier{Kind: storageinfo.KindControllerSerial, Value: "S6NVME0001"})
		g.Nodes = append(g.Nodes, ns)
	}
	r := Plan(Request{Technology: TechZFS, Target: "tank", Member: "vdb", New: "nvme-uuid:uuid.12345678-1234-1234-1234-123456789001"}, Facts{ZFS: zfsReport(t), Graph: g})
	if r.New == nil || r.New.ConfirmWith != "" || r.New.ControllerSerial != "S6NVME0001" || status(r, "new-serial") != "warn" {
		t.Fatalf("%+v %+v", r.New, r.Checks)
	}
}

// Codex review of #232, finding 1: naa.X and eui.X share hex digits. An
// explicit designator picks its own disk in either listing order; a bare-hex
// name matches both and is refused instead of taking the first listed.
func TestAnIdentityMatchingTwoDisksIsRefused(t *testing.T) {
	naa := disk("sdq", "wwn-0x5000cca252c8d2a1", "ZLNAA001", 20*gib)
	naa.PersistentID = "wwn:naa.5000cca252c8d2a1"
	eui := disk("sdr", "scsi-SEUI5000cca252c8d2a1", "ZLEUI001", 20*gib)
	eui.PersistentID = "wwn:eui.5000cca252c8d2a1"
	for _, order := range [][]storageinfo.Node{{naa, eui}, {eui, naa}} {
		g := graph()
		g.Nodes = append(g.Nodes, order...)
		for name, byID := range map[string]string{
			"wwn:eui.5000cca252c8d2a1": "scsi-SEUI5000cca252c8d2a1",
			"wwn:naa.5000cca252c8d2a1": "wwn-0x5000cca252c8d2a1",
		} {
			r := Plan(Request{Technology: TechZFS, Target: "tank", Member: "vdb", New: name}, Facts{ZFS: zfsReport(t), Graph: g})
			if r.New == nil || r.New.ByID != byID {
				t.Fatalf("%s (%s first): %+v %+v", name, order[0].Name, r.New, r.Checks)
			}
		}
		r := Plan(Request{Technology: TechZFS, Target: "tank", Member: "vdb", New: "wwn:0x5000cca252c8d2a1"}, Facts{ZFS: zfsReport(t), Graph: g})
		if r.OK || status(r, "new-identity") != "fail" || len(commands(r)) != 0 {
			t.Fatalf("bare hex (%s first): %+v", order[0].Name, r.Checks)
		}
	}
}

// Codex review of #232, finding 2: a device serial confirms only when no
// other whole disk reports the same value as a serial or controller serial,
// in both directions and when the value is marked ambiguous.
func TestASerialSharedAcrossKindsDoesNotConfirm(t *testing.T) {
	sata := disk("sdq", "ata-DISK_CTRL1", "CTRL1", 20*gib)
	nvme := disk("nvme1n1", "nvme-uuid.12345678-1234-1234-1234-123456789001", "", 20*gib)
	nvme.PersistentID = "nvme-uuid:uuid.12345678-1234-1234-1234-123456789001"
	nvme.Identifiers = append(nvme.Identifiers, storageinfo.Identifier{Kind: storageinfo.KindControllerSerial, Value: "CTRL1"})
	ambiguous := disk("sds", "ata-OTHER", "", 20*gib)
	ambiguous.PersistentID = "wwn:naa.5000cca252c8d2b2"
	ambiguous.Identifiers = append(ambiguous.Identifiers, storageinfo.Identifier{Kind: storageinfo.KindSerial, Value: "SOLO1", Ambiguous: true})
	solo := disk("sdt", "ata-DISK_SOLO1", "SOLO1", 20*gib)
	for _, c := range []struct {
		nodes []storageinfo.Node
		new   string
	}{
		{[]storageinfo.Node{sata, nvme}, "serial:CTRL1"},
		{[]storageinfo.Node{sata, nvme}, "nvme-uuid:uuid.12345678-1234-1234-1234-123456789001"},
		{[]storageinfo.Node{solo, ambiguous}, "serial:SOLO1"},
	} {
		g := graph()
		g.Nodes = append(g.Nodes, c.nodes...)
		r := Plan(Request{Technology: TechZFS, Target: "tank", Member: "vdb", New: c.new}, Facts{ZFS: zfsReport(t), Graph: g})
		if r.New == nil || r.New.ConfirmWith != "" {
			t.Fatalf("%s: %+v", c.new, r.New)
		}
	}
	g := graph()
	g.Nodes = append(g.Nodes, sata)
	if r := Plan(Request{Technology: TechZFS, Target: "tank", Member: "vdb", New: "serial:CTRL1"}, Facts{ZFS: zfsReport(t), Graph: g}); r.New == nil || r.New.ConfirmWith != "CTRL1" {
		t.Fatalf("unique serial: %+v", r.New)
	}
}

// Codex second pass on #232, finding 1: with only the other designator's
// disk present, an explicit naa. or eui. name matches nothing.
func TestAnExplicitDesignatorDoesNotMatchTheOtherType(t *testing.T) {
	naa := disk("sdq", "wwn-0x5000cca252c8d2a1", "ZLNAA001", 20*gib)
	naa.PersistentID = "wwn:naa.5000cca252c8d2a1"
	eui := disk("sdr", "scsi-SEUI5000cca252c8d2a1", "ZLEUI001", 20*gib)
	eui.PersistentID = "wwn:eui.5000cca252c8d2a1"
	for _, c := range []struct {
		present storageinfo.Node
		name    string
	}{
		{eui, "wwn:naa.5000cca252c8d2a1"},
		{naa, "wwn:eui.5000cca252c8d2a1"},
	} {
		g := graph()
		g.Nodes = append(g.Nodes, c.present)
		r := Plan(Request{Technology: TechZFS, Target: "tank", Member: "vdb", New: c.name}, Facts{ZFS: zfsReport(t), Graph: g})
		if r.OK || status(r, "new-present") != "fail" || len(commands(r)) != 0 {
			t.Fatalf("%s with only %s: %+v", c.name, c.present.PersistentID, r.Checks)
		}
		// The matching designator, and a bare-hex spelling, still resolve.
		same := "wwn:" + strings.TrimPrefix(c.present.PersistentID, "wwn:")
		for _, ok := range []string{same, "wwn:0x5000CCA252C8D2A1"} {
			if ok == "wwn:0x5000CCA252C8D2A1" && c.present.Name == "sdr" {
				continue // 0x5... reads as NAA, so it names the NAA disk only
			}
			r := Plan(Request{Technology: TechZFS, Target: "tank", Member: "vdb", New: ok}, Facts{ZFS: zfsReport(t), Graph: g})
			if r.New == nil || r.New.ByID == "" {
				t.Fatalf("%s: %+v", ok, r.Checks)
			}
		}
	}
}
