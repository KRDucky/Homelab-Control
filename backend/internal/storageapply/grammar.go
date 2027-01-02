// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package storageapply

import (
	"regexp"
	"strings"
)

// storageByID is a whole disk or one partition, named by the persistent
// identities udev builds. Kernel names (/dev/sdX) are never accepted.
var storageByID = regexp.MustCompile(`^/dev/disk/by-id/(wwn-0x[0-9a-fA-F]{16}|wwn-0x[0-9a-fA-F]{32}|nvme-eui\.[0-9a-fA-F]{16}|nvme-uuid\.[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}|ata-[A-Za-z0-9._-]+|scsi-[A-Za-z0-9._-]+|virtio-[A-Za-z0-9._-]+)(-part[1-9][0-9]{0,2})?$`)

// anyPartSuffix is any -part<digits> ending; only the canonical form udev
// builds (1-999, no leading zero) is a partition. "-part0" or "-part01"
// would otherwise be read as part of an ata-/scsi-/virtio- name and taken
// for a whole disk (independent review, #243).
var anyPartSuffix = regexp.MustCompile(`-part[0-9]+$`)

// PartSuffix is the canonical partition suffix of a by-id path: "-part"
// and a number from 1 to 999 without a leading zero.
var PartSuffix = regexp.MustCompile(`-part([1-9][0-9]{0,2})$`)

// ValidByID accepts one by-id path of a disk or partition.
func ValidByID(p string) bool {
	if len(p) < 20 || len(p) > 128 || strings.Contains(p, "..") || strings.Contains(p, "//") {
		return false
	}
	if anyPartSuffix.MatchString(p) && !PartSuffix.MatchString(p) {
		return false
	}
	return storageByID.MatchString(p)
}

// ValidWholeDiskByID accepts one by-id path of a whole disk.
func ValidWholeDiskByID(p string) bool {
	return ValidByID(p) && !strings.Contains(p, "-part")
}

// Argv the helper runs, by kind. Nothing else is ever executed.
func gptArgv(byID string) []string {
	return []string{"sfdisk", "--wipe=always", "--wipe-partitions=always", "--", byID}
}

func gptReadArgv(byID string) []string { return []string{"sfdisk", "--json", "--", byID} }

// mkfsArgv is the one format command of each filesystem kind: quiet, no
// force flag. mkfs.xfs and mkfs.btrfs also refuse an existing signature
// without -f; mkfs.ext4 -q does not ask, so the plan checks the disk first.
func mkfsArgv(tool, byID string) []string { return []string{tool, "-q", "--", byID} }

// mkfsTools are the format commands the grammar admits.
var mkfsTools = map[string]bool{"mkfs.ext4": true, "mkfs.xfs": true, "mkfs.btrfs": true}

// ValidArgv is the closed grammar of hc-storage-apply:
//
//	sfdisk --wipe=always --wipe-partitions=always -- <whole-disk by-id>   (script on stdin)
//	sfdisk --json -- <whole-disk by-id>                                   (read-back)
//	mkfs.ext4 -q -- <by-id>
//	mkfs.xfs -q -- <by-id>
//	mkfs.btrfs -q -- <by-id>
//	systemctl daemon-reload
//	systemctl start -- <mount unit of a ValidMountPath>
//	systemctl stop -- <mount unit of a ValidMountPath>
//
// No --force, -F, --no-reread or any caller option. The helper checks every
// argv against this immediately before exec, whatever the planner returned.
func ValidArgv(a []string) bool {
	for _, x := range a {
		if x == "" || strings.ContainsAny(x, " \t\r\n\x00") {
			return false
		}
	}
	switch {
	case len(a) == 5 && a[0] == "sfdisk" && a[1] == "--wipe=always" && a[2] == "--wipe-partitions=always" && a[3] == "--":
		return ValidWholeDiskByID(a[4])
	case len(a) == 4 && a[0] == "sfdisk" && a[1] == "--json" && a[2] == "--":
		return ValidWholeDiskByID(a[3])
	case len(a) == 4 && mkfsTools[a[0]] && a[1] == "-q" && a[2] == "--":
		return ValidByID(a[3])
	case len(a) == 2 && a[0] == "systemctl" && a[1] == "daemon-reload":
		return true
	case len(a) == 4 && a[0] == "systemctl" && (a[1] == "start" || a[1] == "stop") && a[2] == "--":
		return mountUnitRE.MatchString(a[3])
	}
	return validLVMArgv(a)
}

// UsesDevice reports whether an argv writes or reads a disk. Those run on the
// pinned device (/dev/fd/3); systemctl never gets one.
func UsesDevice(a []string) bool {
	return len(a) > 0 && (a[0] == "sfdisk" || mkfsTools[a[0]])
}

// ReadsStdin reports whether an argv takes its input on stdin. Only the GPT
// write does; every other command gets an empty stdin.
func ReadsStdin(a []string) bool {
	return len(a) == 5 && a[0] == "sfdisk" && a[1] == "--wipe=always"
}
