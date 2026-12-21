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
