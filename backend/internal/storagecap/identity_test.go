// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package storagecap

import "testing"

// HC-016 F-1: spellings of one WWN or NVMe UUID are one device.
func TestOverlapSeesOneDiskAcrossSpellings(t *testing.T) {
	for _, pair := range [][2]DeviceRef{
		{{IdentityWWN, "naa.5000cca252c8d2a1"}, {IdentityWWN, "0x5000CCA252C8D2A1"}},
		{{IdentityWWN, "naa.5000cca252c8d2a1"}, {IdentityWWN, "5000cca252c8d2a1"}},
		{{IdentityNVMeUUID, "uuid.12345678-1234-1234-1234-123456789abc"}, {IdentityNVMeUUID, "12345678-1234-1234-1234-123456789ABC"}},
	} {
		if !Overlap([]Claim{{pair[0], "zfs:tank"}, {pair[1], "md:md0"}}) {
			t.Fatalf("%v and %v are one disk", pair[0], pair[1])
		}
		if DigestDevices(pair[:1]) != DigestDevices(pair[1:]) {
			t.Fatalf("digest differs: %v %v", pair[0], pair[1])
		}
	}
	if Overlap([]Claim{{DeviceRef{IdentitySerial, "ABC123"}, "zfs:tank"}, {DeviceRef{IdentitySerial, "abc123"}, "md:md0"}}) {
		t.Fatal("serials are case-sensitive vendor strings")
	}
}

func TestCanonicalIdentity(t *testing.T) {
	ok := []struct {
		kind IdentityKind
		in   string
		eui  bool
		want string
	}{
		{IdentityWWN, "naa.5000CCA252C8D2A1", false, "naa.5000cca252c8d2a1"},
		{IdentityWWN, "0x5000cca252c8d2a1", false, "naa.5000cca252c8d2a1"},
		{IdentityWWN, "5000cca252c8d2a1", true, "eui.5000cca252c8d2a1"},
		{IdentityWWN, "0xa000cca252c8d2a1", false, "eui.a000cca252c8d2a1"},
		{IdentityWWN, "naa.6000c29f0e1c2d3a4b5c6d7e8f901234", false, "naa.6000c29f0e1c2d3a4b5c6d7e8f901234"},
		{IdentityWWN, "EUI.0025388B71B2C3D4E5F6A7B8", false, "eui.0025388b71b2c3d4e5f6a7b8"},
		{IdentityNVMeUUID, "12345678-1234-1234-1234-123456789ABC", false, "uuid.12345678-1234-1234-1234-123456789abc"},
		{IdentityNVMeUUID, "uuid.12345678-1234-1234-1234-123456789abc", false, "uuid.12345678-1234-1234-1234-123456789abc"},
		{IdentitySerial, "WD-WCAY12345678", false, "WD-WCAY12345678"},
	}
	for _, c := range ok {
		if got, valid := CanonicalIdentity(c.kind, c.in, c.eui); !valid || got != c.want {
			t.Errorf("%s %q: %q %v, want %q", c.kind, c.in, got, valid, c.want)
		}
	}
	bad := []struct {
		kind IdentityKind
		in   string
	}{
		{IdentityWWN, "0x0000000000000000"},
		{IdentityWWN, "naa.3000cca252c8d2a1"}, // NAA type 3: locally assigned
		{IdentityWWN, "naa.5000cca252c8d2"},   // truncated
		{IdentityWWN, "eui.00000000000000000000000000000000"},
		{IdentityWWN, "uuid.12345678-1234-1234-1234-123456789abc"},
		{IdentityWWN, "5000cca252c8d2zz"},
		{IdentityNVMeUUID, "00000000-0000-0000-0000-000000000000"},
		{IdentityNVMeUUID, "naa.5000cca252c8d2a1"},
		// Codex review of #232, finding 4: a hyphen in a hex group.
		{IdentityNVMeUUID, "12345678-1234-1234-1234-123456789ab-"},
		{IdentityNVMeUUID, "12345678-1234-1234-1234-1234567-9abc"},
		{IdentityNVMeUUID, "uuid.12345678-1234-1234-1234-12345678-abc"},
		{IdentitySerial, ""},
		{IdentitySerial, " PADDED "},
		{IdentityByID, "wwn-0x5000cca252c8d2a1"},
		{IdentityKernel, "sda"},
	}
	for _, c := range bad {
		if got, valid := CanonicalIdentity(c.kind, c.in, false); valid {
			t.Errorf("%s %q accepted as %q", c.kind, c.in, got)
		}
	}
}

func BenchmarkIdentityKey(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = IdentityKey(IdentityWWN, "0x5000CCA252C8D2A1")
		_ = IdentityKey(IdentityNVMeUUID, "uuid.12345678-1234-1234-1234-123456789abc")
	}
}
