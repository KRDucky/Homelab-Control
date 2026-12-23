// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package storageapply

import (
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

func vpd80(serial string) string {
	return string([]byte{0, 0x80, 0, byte(len(serial))}) + serial
}

func TestIdentityKeyAcceptsEverySpelling(t *testing.T) {
	for _, v := range []string{"naa.5000C500DEADBE01", "0x5000c500deadbe01", "5000c500deadbe01"} {
		if got := identityKey("wwn", v); got != "wwn:5000c500deadbe01" {
			t.Fatalf("%s: %s", v, got)
		}
	}
	if identityKey("nvme-uuid", "uuid.1B4E28BA-2FA1-11D2-883F-0016D3CCA427") != identityKey("nvme-uuid", "1b4e28ba-2fa1-11d2-883f-0016d3cca427") {
		t.Fatal("nvme-uuid spellings differ")
	}
	if wwidKey("t10.ATA     QEMU HARDDISK") != "" || wwidKey("nvme.8086-5048") != "" {
		t.Fatal("vendor wwid forms are not identities")
	}
}

func TestVPDSerial(t *testing.T) {
	if got := vpdSerial([]byte(vpd80("  HCTESTB01  "))); got != "HCTESTB01" {
		t.Fatalf("%q", got)
	}
	for _, bad := range [][]byte{nil, {0, 0x83, 0, 2, 'a', 'b'}, {0, 0x80}} {
		if vpdSerial(bad) != "" {
			t.Fatalf("%v", bad)
		}
	}
	// A length beyond the page is a truncated page: no identity (Codex
	// review of #237, finding 7).
	if got := vpdSerial([]byte{0, 0x80, 0, 40, 'X', 'Y', 'Z'}); got != "" {
		t.Fatalf("truncated page accepted as %q", got)
	}
}

func identityFixture(t *testing.T) string {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "sys/block/vda/serial"), "HCTESTA01")
	writeFile(t, filepath.Join(root, "sys/block/sda/device/wwid"), "naa.5000c500deadbe01\n")
	writeFile(t, filepath.Join(root, "sys/block/sda/device/vpd_pg80"), vpd80("HCTESTB01"))
	writeFile(t, filepath.Join(root, "sys/block/nvme0n1/wwid"), "eui.5cd2e44eaa350100\n")
	writeFile(t, filepath.Join(root, "sys/block/nvme0n1/device/serial"), "SHAREDCTRL\n")
	writeFile(t, filepath.Join(root, "sys/block/loop0/serial"), "HCTESTA01")
	return root
}

func TestDiskIdentitiesReadsWhatTheDiskReports(t *testing.T) {
	d := Disks{Root: identityFixture(t)}
	for disk, want := range map[string][]string{
		"vda":     {"serial:HCTESTA01"},
		"sda":     {"wwn:5000c500deadbe01", "serial:HCTESTB01"},
		"nvme0n1": {"wwn:5cd2e44eaa350100"},
	} {
		got, err := d.diskIdentities(disk)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("%s: %v %v", disk, got, err)
		}
	}
}

func TestOtherIdentitiesSkipsItselfAndNonDisks(t *testing.T) {
	d := Disks{Root: identityFixture(t)}
	others, err := d.otherIdentities("vda")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := others["serial:HCTESTA01"]; ok {
		t.Fatalf("loop0 or vda itself counted: %v", others)
	}
	if others["wwn:5000c500deadbe01"] != "sda" {
		t.Fatalf("%v", others)
	}
}

func TestReviewRefusesAnIdentityTheDiskDoesNotReport(t *testing.T) {
	h := &FakeHost{Facts: func(int) DeviceFact {
		f := ready()
		f.Identities = []string{"wwn:5000c500deadbe02"}
		return f
	}}
	res := Review(h, mkfsReq())
	if res.Code != CodePolicy || !strings.Contains(res.Refused, "does not report") || h.writes() != 0 {
		t.Fatalf("%+v", res)
	}
}

func TestReviewRefusesAnIdentityAnotherDiskReports(t *testing.T) {
	h := &FakeHost{Facts: func(int) DeviceFact {
		f := ready()
		f.Shared = map[string]string{identityKey("wwn", testWWN): "sdb"}
		return f
	}}
	res := Review(h, mkfsReq())
	if res.Code != CodePolicy || !strings.Contains(res.Refused, "sdb") || h.writes() != 0 {
		t.Fatalf("%+v", res)
	}
}

func TestInspectReadsTheDiskIdentityForAPartition(t *testing.T) {
	// The partition fixture of TestPartitionParentDisk plus the disk's serial.
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "sys/block/vda/serial"), "HCTESTA01")
	writeFile(t, filepath.Join(root, "sys/block/vdb/serial"), "HCTESTA01")
	d := Disks{Root: root}
	ids, err := d.diskIdentities("vda")
	if err != nil || !slices.Equal(ids, []string{"serial:HCTESTA01"}) {
		t.Fatalf("%v %v", ids, err)
	}
	others, err := d.otherIdentities("vda")
	if err != nil || others["serial:HCTESTA01"] != "vdb" {
		t.Fatalf("a cloned serial on vdb is not seen: %v %v", others, err)
	}
}

func TestOptionalTextTreatsNoDesignatorAsNoIdentity(t *testing.T) {
	// A sysfs attribute that fails to read with EINVAL is not a regular file
	// we can build in a fixture; check the classification on a directory,
	// which readText refuses, and on a missing file.
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "sys/block/sda/device/wwid/x"), "")
	d := Disks{Root: root}
	if v, err := d.optionalText("/sys/block/sda/serial", 64); v != "" || err != nil {
		t.Fatalf("missing: %q %v", v, err)
	}
	if _, err := d.optionalText("/sys/block/sda/device/wwid", 64); err == nil || !strings.Contains(err.Error(), "identity (/sys/block/sda/device/wwid)") {
		t.Fatalf("a non-file attribute must refuse: %v", err)
	}
}

func TestNoDesignator(t *testing.T) {
	for _, e := range []syscall.Errno{syscall.ENOENT, syscall.EINVAL, syscall.ENXIO, syscall.ENODATA} {
		if !noDesignator(&fs.PathError{Op: "open", Path: "/sys/block/sda/device/wwid", Err: e}) {
			t.Errorf("%v is no designator", e)
		}
	}
	for _, e := range []syscall.Errno{syscall.EIO, syscall.EACCES, syscall.ELOOP} {
		if noDesignator(&fs.PathError{Op: "open", Path: "/sys/block/sda/device/wwid", Err: e}) {
			t.Errorf("%v must refuse", e)
		}
	}
}
