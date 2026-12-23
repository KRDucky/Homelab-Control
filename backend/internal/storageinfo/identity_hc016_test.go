// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package storageinfo

import "testing"

// HC-016 moved the naa./eui./uuid. checks into storagecap. This pins the
// inventory classification of every input class to what it was before.
func TestCanonicalWWIDClassesUnchanged(t *testing.T) {
	for _, c := range []struct{ in, kind, value string }{
		{"naa.5000CCA252C8D2A1", KindWWN, "naa.5000cca252c8d2a1"},
		{" naa.6000c29f0e1c2d3a4b5c6d7e8f901234 ", KindWWN, "naa.6000c29f0e1c2d3a4b5c6d7e8f901234"},
		{"naa.2000cca252c8d2a1", KindWWN, "naa.2000cca252c8d2a1"},
		{"eui.0025388b71b2c3d4", KindWWN, "eui.0025388b71b2c3d4"},
		{"eui.0025388b71b2c3d4e5f6a7b8", KindWWN, "eui.0025388b71b2c3d4e5f6a7b8"},
		{"EUI.0025388B71B2C3D4E5F6A7B8C9D0E1F2", KindWWN, "eui.0025388b71b2c3d4e5f6a7b8c9d0e1f2"},
		{"uuid.12345678-1234-1234-1234-123456789ABC", KindNamespaceUUID, "uuid.12345678-1234-1234-1234-123456789abc"},
		{"t10.ATA     EXAMPLE DISK", KindT10VendorID, "t10.ATA     EXAMPLE DISK"},
		{"nvme.8086-1234", KindNVMeVendorID, "nvme.8086-1234"},
		{"naa.3000cca252c8d2a1", KindWWIDUnclassified, "naa.3000cca252c8d2a1"},
		{"naa.0000000000000000", KindWWIDUnclassified, "naa.0000000000000000"},
		{"eui.00000000000000000000000000000000", KindWWIDUnclassified, "eui.00000000000000000000000000000000"},
		{"uuid.00000000-0000-0000-0000-000000000000", KindWWIDUnclassified, "uuid.00000000-0000-0000-0000-000000000000"},
		{"5000cca252c8d2a1", KindWWIDUnclassified, "5000cca252c8d2a1"},
	} {
		kind, value, ok := CanonicalWWID(c.in)
		if !ok || kind != c.kind || value != c.value {
			t.Errorf("%q: %s %q %v, want %s %q", c.in, kind, value, ok, c.kind, c.value)
		}
	}
	if _, _, ok := CanonicalWWID("  "); ok {
		t.Error("blank wwid accepted")
	}
	for raw, failed := range map[string]bool{"naa.3000cca252c8d2a1": true, "eui.0000000000000000": true, "naa.5000cca252c8d2a1": false, "t10.X": false} {
		if failedDesignator(raw) != failed {
			t.Errorf("failedDesignator(%q) != %v", raw, failed)
		}
	}
}
