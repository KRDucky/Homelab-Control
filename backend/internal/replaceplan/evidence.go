// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package replaceplan

import (
	"fmt"
	"strings"
)

// DeviceEvidence is what hc-storage-replace reads from the new disk itself,
// independent of lsblk and the udev database: the kernel's answer to an
// exclusive open, wipefs's direct signature scan (every known magic at every
// offset, including the end-of-disk md, ZFS and GPT backup labels), the
// partitions and holders in sysfs, and the first and last MiB of data.
type DeviceEvidence struct {
	Err        string   `json:"error,omitempty"`
	Busy       bool     `json:"busy,omitempty"`
	Signatures []string `json:"signatures,omitempty"`
	Partitions []string `json:"partitions,omitempty"`
	Holders    []string `json:"holders,omitempty"`
	DataAtEnds bool     `json:"data_at_ends,omitempty"`
}

// ApplyDeviceEvidence adds the "new-blank-direct" check to a report: the disk
// is certified blank only when it was read and every direct source agrees.
// lsblk alone never certifies a disk.
func ApplyDeviceEvidence(rep *Report, ev DeviceEvidence) {
	if rep.New == nil {
		return
	}
	d := rep.New.ByID
	var why []string
	switch {
	case ev.Err != "":
		why = append(why, "it could not be read directly ("+ev.Err+"), so it cannot be certified blank")
	default:
		if ev.Busy {
			why = append(why, "the kernel refuses an exclusive open (it is mounted, swap, or held by md, device-mapper or ZFS)")
		}
		if len(ev.Signatures) > 0 {
			why = append(why, "signatures on the disk: "+strings.Join(ev.Signatures, ", "))
		}
		if len(ev.Partitions) > 0 {
			why = append(why, "partitions: "+strings.Join(ev.Partitions, ", "))
		}
		if len(ev.Holders) > 0 {
			why = append(why, "held by: "+strings.Join(ev.Holders, ", "))
		}
	}
	if len(why) > 0 {
		rep.Checks = append(rep.Checks, Check{ID: "new-blank-direct", Status: "fail",
			Detail: fmt.Sprintf("%s is not blank: %s; clear it deliberately first, this tool never wipes a disk", d, strings.Join(why, "; "))})
		rep.OK = false
		return
	}
	if ev.DataAtEnds {
		rep.Checks = append(rep.Checks, Check{ID: "new-blank-direct", Status: "warn",
			Detail: d + " has no known signature, partition or holder, but its first or last MiB is not zero; it will be overwritten"})
		return
	}
	rep.Checks = append(rep.Checks, Check{ID: "new-blank-direct", Status: "pass",
		Detail: d + " read directly: exclusive open succeeds, wipefs finds no signature, no partitions or holders, first and last MiB are zero"})
}
