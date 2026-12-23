// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package storageapply

import (
	"errors"
	"io/fs"
	"os"
	"strings"
	"syscall"
)

// maxDisks bounds the scan for other disks that report the same identity.
const maxDisks = 4096

// identityKey spells a persist identity the way the helper compares it: a WWN
// as lowercase hex without "naa.", "eui." or "0x"; an NVMe UUID lowercase
// without "uuid."; a serial verbatim. The broker accepts the udev spellings
// (0x<hex>, bare UUID) and the inventory spellings (naa./eui./uuid.).
func identityKey(kind, value string) string {
	switch kind {
	case "wwn":
		v := strings.ToLower(strings.TrimSpace(value))
		for _, p := range []string{"naa.", "eui.", "0x"} {
			v = strings.TrimPrefix(v, p)
		}
		return "wwn:" + v
	case "nvme-uuid":
		return "nvme-uuid:" + strings.TrimPrefix(strings.ToLower(strings.TrimSpace(value)), "uuid.")
	default:
		return kind + ":" + value
	}
}

// wwidKey reads a kernel wwid ("naa.<hex>", "eui.<hex>", "uuid.<uuid>"). The
// t10. and nvme. forms are vendor strings, not persist identities.
func wwidKey(raw string) string {
	v := strings.ToLower(strings.TrimSpace(raw))
	switch {
	case strings.HasPrefix(v, "naa."), strings.HasPrefix(v, "eui."):
		return identityKey("wwn", v)
	case strings.HasPrefix(v, "uuid."):
		return identityKey("nvme-uuid", v)
	}
	return ""
}

// vpdSerial reads the unit serial number from a SCSI VPD page 0x80 (SPC-4
// 7.8.19): bytes 2-3 are the page length, the serial follows from byte 4,
// space padded.
func vpdSerial(page []byte) string {
	if len(page) < 4 || page[1] != 0x80 {
		return ""
	}
	n := int(page[2])<<8 | int(page[3])
	if n > len(page)-4 {
		return "" // truncated: not a reliable identity
	}
	return strings.Trim(string(page[4:4+n]), " \x00")
}

// diskIdentities lists the identities a whole disk reports about itself in
// sysfs, as identityKey keys: its wwid (NVMe namespaces and SCSI devices,
// including ATA behind libata), the virtio-blk serial, and the SCSI unit
// serial (VPD 0x80). An NVMe controller serial is shared by namespaces and
// is not a disk identity here.
func (d Disks) diskIdentities(disk string) ([]string, error) {
	var keys []string
	add := func(k string) {
		if k != "" && !strings.HasSuffix(k, ":") {
			keys = append(keys, k)
		}
	}
	base := "/sys/block/" + disk
	for _, rel := range []string{"/wwid", "/device/wwid"} {
		v, err := d.optionalText(base+rel, 256)
		if err != nil {
			return nil, err
		}
		add(wwidKey(v))
	}
	v, err := d.optionalText(base+"/serial", 256)
	if err != nil {
		return nil, err
	}
	if s := strings.TrimSpace(v); s != "" {
		add(identityKey("serial", s))
	}
	page, err := d.optionalText(base+"/device/vpd_pg80", 260)
	if err != nil {
		return nil, err
	}
	if s := vpdSerial([]byte(page)); s != "" {
		add(identityKey("serial", s))
	}
	return keys, nil
}

// otherIdentities maps each identity another whole disk reports to that disk's
// name. Two paths to one disk (multipath) or two disks with a cloned serial
// both show here, and a write tied to such an identity is refused.
func (d Disks) otherIdentities(disk string) (map[string]string, error) {
	entries, err := os.ReadDir(d.path("/sys/block"))
	if err != nil {
		return nil, unreadable("list (/sys/block)")
	}
	if len(entries) > maxDisks {
		return nil, refuse(CodePolicy, "too many block devices to check identities")
	}
	out := map[string]string{}
	for _, e := range entries {
		name := e.Name()
		if name == disk || skipDisk(name) {
			continue
		}
		keys, err := d.diskIdentities(name)
		if err != nil {
			return nil, err
		}
		for _, k := range keys {
			out[k] = name
		}
	}
	return out, nil
}

// skipDisk names devices that are not disks: loop and RAM devices, device
// mapper and md arrays (built on disks), optical and network block devices.
func skipDisk(name string) bool {
	for _, p := range []string{"loop", "ram", "zram", "dm-", "md", "sr", "nbd"} {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

// optionalText reads a sysfs attribute that a device may not have: a missing
// file is "", and so is EINVAL, ENXIO or ENODATA, which the kernel returns for
// an identity attribute of a device that has no such designator (a SCSI disk
// without a WWN reads device/wwid as EINVAL). Any other failure refuses.
func (d Disks) optionalText(rel string, limit int64) (string, error) {
	v, err := readText(d.path(rel), limit)
	if noDesignator(err) {
		return "", nil
	}
	if err != nil {
		return "", unreadable("identity (" + rel + ")")
	}
	return v, nil
}

// noDesignator reports whether a read error means the device has no such
// identity attribute, rather than a failure to read one.
func noDesignator(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.EINVAL) ||
		errors.Is(err, syscall.ENXIO) || errors.Is(err, syscall.ENODATA)
}
