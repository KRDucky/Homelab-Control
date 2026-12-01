// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package storageprobe

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"homelab-control/backend/internal/storagetools"
)

func TestReadByIDMapsLinksToReportedDevices(t *testing.T) {
	dir := t.TempDir()
	for name, target := range map[string]string{
		"virtio-NEW1":        "../../vdx",
		"wwn-0x5000c500a1b2": "../../vdx",
		"virtio-OLD":         "../../vdb",
		"virtio-OLD-part1":   "../../vdb1",
		"ata-ghost":          "../../sdz",
		"bad name":           "../../vdb",
	} {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	got := readByID(dir, []storagetools.BlockDevice{{KName: "vdx"}, {KName: "vdb"}, {KName: "vdb1"}})
	want := map[string][]string{
		"vdx":  {"virtio-NEW1", "wwn-0x5000c500a1b2"},
		"vdb":  {"virtio-OLD"},
		"vdb1": {"virtio-OLD-part1"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v", got)
	}
	if readByID(filepath.Join(dir, "absent"), nil) != nil {
		t.Fatal("a missing directory must give no map")
	}
}
