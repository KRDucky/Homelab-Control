// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package ops

import (
	"context"
	"encoding/json"
	"testing"

	"homelab-control/backend/internal/broker/proto"
	. "homelab-control/backend/internal/broker/types"
	"homelab-control/backend/internal/storageapply"
)

// HC-016 F-1: every spelling of one disk's WWN is one target, so a plan made
// in one spelling applies with another and the journal names the disk once.
func TestExt4FormatWWNSpellingsAreOneTarget(t *testing.T) {
	e := newApplyEnv(t)
	p := ext4Plan(t, e)
	for _, v := range []string{"0x5000CCA252C8D2A1", "5000cca252c8d2a1", "NAA.5000CCA252C8D2A1"} {
		if _, err := ext4FormatPlan(context.Background(), e.env, ext4Raw(ext4TestByID, "wwn", v)); err != nil {
			t.Fatalf("%s: %v", v, err)
		}
	}
	got, err := ext4FormatApply(context.Background(), e.env, ext4ApplyRaw(ext4TestByID, "wwn", "0x5000CCA252C8D2A1", p.Token))
	if err != nil || got.(Ext4FormatOutcome).Outcome != OutcomeSucceeded || e.host.ran() != 1 {
		t.Fatalf("apply in another spelling: %v %+v runs %d", err, got, e.host.ran())
	}
}

// HC-016 F-2: placeholder and locally assigned designators are never a
// persist identity, as in the inventory. They are refused before the helper.
func TestExt4FormatRefusesPlaceholderDesignators(t *testing.T) {
	e := newApplyEnv(t)
	for _, c := range []struct{ byID, kind, value string }{
		{"/dev/disk/by-id/wwn-0x0000000000000000", "wwn", "0x0000000000000000"},
		{"/dev/disk/by-id/wwn-0x0000000000000000", "wwn", "naa.0000000000000000"},
		{"/dev/disk/by-id/wwn-0x3000cca252c8d2a1", "wwn", "naa.3000cca252c8d2a1"},
		// Review finding 1: the bare and 0x spellings of a type-3 value
		// must not slip through as an EUI on an NAA (wwn-0x) path.
		{"/dev/disk/by-id/wwn-0x3000cca252c8d2a1", "wwn", "0x3000cca252c8d2a1"},
		{"/dev/disk/by-id/wwn-0x3000cca252c8d2a1", "wwn", "3000cca252c8d2a1"},
		// Review finding 3: an explicit eui. spelling does not name a wwn-0x
		// path, so one disk never gets two journal targets.
		{ext4TestByID, "wwn", "eui.5000cca252c8d2a1"},
		{"/dev/disk/by-id/nvme-uuid.00000000-0000-0000-0000-000000000000", "nvme-uuid", "00000000-0000-0000-0000-000000000000"},
	} {
		if _, err := ext4FormatPlan(context.Background(), e.env, ext4Raw(c.byID, c.kind, c.value)); code(err) != proto.CodeBadRequest {
			t.Fatalf("%s %s accepted: %v", c.kind, c.value, err)
		}
	}
	if e.calls != 0 || e.host.ran() != 0 || e.env.Writes.Outstanding() != 0 {
		t.Fatal("a refused identity reached the helper, issued a token or ran mkfs")
	}
}

// HC-016 F-3: the inventory's own spellings are accepted when they agree with
// the by-id path, and an EUI by-id path needs an EUI identity.
func TestExt4FormatAcceptsInventorySpellings(t *testing.T) {
	for _, c := range []struct{ byID, kind, value, key string }{
		{"/dev/disk/by-id/wwn-0x6000c29f0e1c2d3a4b5c6d7e8f901234", "wwn", "naa.6000c29f0e1c2d3a4b5c6d7e8f901234", "wwn:6000c29f0e1c2d3a4b5c6d7e8f901234"},
		{"/dev/disk/by-id/nvme-eui.0025388b71b2c3d4", "wwn", "eui.0025388b71b2c3d4", "wwn:0025388b71b2c3d4"},
		{"/dev/disk/by-id/nvme-uuid.12345678-1234-1234-1234-123456789abc", "nvme-uuid", "uuid.12345678-1234-1234-1234-123456789abc", "nvme-uuid:12345678-1234-1234-1234-123456789abc"},
	} {
		e := newApplyEnv(t)
		e.host.fact = func(int) storageapply.DeviceFact {
			return storageapply.DeviceFact{BlockDevice: true, Rdev: "254:0", Identities: []string{c.key}}
		}
		if _, err := ext4FormatPlan(context.Background(), e.env, ext4Raw(c.byID, c.kind, c.value)); err != nil {
			t.Fatalf("%s %s refused: %v", c.kind, c.value, err)
		}
	}
	e := newApplyEnv(t)
	if _, err := ext4FormatPlan(context.Background(), e.env, ext4Raw("/dev/disk/by-id/nvme-eui.5000cca252c8d2a1", "wwn", "naa.5000cca252c8d2a1")); code(err) != proto.CodeBadRequest {
		t.Fatalf("an NVMe EUI path accepted an NAA identity: %v", err)
	}
}

// HC-016: partition.apply shares the identity rules: a plan made in one
// spelling applies with another, and placeholder designators are refused.
func TestPartitionIdentitySpellings(t *testing.T) {
	e := newApplyEnv(t)
	raw := func(byID, value string) json.RawMessage {
		b, _ := json.Marshal(partApplyArgs{ByID: byID, IdentityKind: "wwn", IdentityValue: value,
			Confirm: []string{"partition"}, DiskBytes: testDiskBytes, Parts: partSlice()})
		return b
	}
	for _, c := range []struct{ byID, value string }{
		{"/dev/disk/by-id/wwn-0x0000000000000000", "0x0000000000000000"},
		{"/dev/disk/by-id/wwn-0x3000cca252c8d2a1", "0x3000cca252c8d2a1"},
		{ext4TestByID, "eui.5000cca252c8d2a1"},
	} {
		if _, err := partApplyPlan(context.Background(), e.env, raw(c.byID, c.value)); code(err) != proto.CodeBadRequest {
			t.Fatalf("%s accepted: %v", c.value, err)
		}
	}
	plan, err := partApplyPlan(context.Background(), e.env, raw(ext4TestByID, "0x5000CCA252C8D2A1"))
	if err != nil {
		t.Fatal(err)
	}
	if plan.(PartitionWritePlan).IdentityKind != "wwn" {
		t.Fatalf("%+v", plan)
	}
	// Codex review of #232, finding 5: apply the plan with another spelling
	// of the same identity; sfdisk runs once on the planned disk.
	applyRaw, _ := json.Marshal(partApplyApplyArgs{
		ByID: ext4TestByID, IdentityKind: "wwn", IdentityValue: "naa.5000cca252c8d2a1",
		Confirm: []string{"partition"}, DiskBytes: testDiskBytes, Parts: partSlice(), Token: plan.(PartitionWritePlan).Token,
	})
	got, err := partApplyApply(context.Background(), e.env, applyRaw)
	if err != nil || got.(PartitionWriteOutcome).Outcome != OutcomeSucceeded || e.host.ran() != 1 || e.host.writes[0][len(e.host.writes[0])-1] != ext4TestByID {
		t.Fatalf("cross-spelling apply: %+v %v writes=%v", got, err, e.host.writes)
	}
}
