// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package storageapply

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// LVM2 (S3, kind lvm.raid.create). Every command runs as `lvm <command>` from
// the one trusted lvm binary, and every command that can write is limited with
// --devices to exactly the reviewed disks, so LVM cannot touch another PV
// whatever the host's filter or devices file says.
//
// --yes is in the grammar for pvcreate, lvcreate and lvconvert only: LVM asks
// before wiping an old partition-table or filesystem signature (pvcreate), a
// signature inside the new LV's area (lvcreate), or the cache volume's
// contents (lvconvert). Each disk was reviewed as eligible and the person
// confirmed erasing it. -ff (overwrite an existing PV) is never used: a disk
// with LVM metadata is refused at review and pvcreate refuses it again.

// LVMTag marks a volume group Homelab Control created. Later kinds act only on
// tagged groups.
const LVMTag = "homelab-control"

// LVMExtent is the physical extent size of the groups Homelab Control creates.
const LVMExtent uint64 = 4 << 20

// lvmPEStart is pvcreate's default data offset (1 MiB alignment).
const lvmPEStart uint64 = 1 << 20

var (
	lvmNameRE   = regexp.MustCompile(`^[a-z][a-z0-9_]{0,30}$`)
	lvmNumberRE = regexp.MustCompile(`^[1-9][0-9]{0,9}$`)
)

// lvmReserved are name parts LVM keeps for its own sub-volumes (lvm(8), VALID
// NAMES). "snapshot" and "pvmove" are reserved as whole names or prefixes only.
var lvmReserved = []string{"_cdata", "_cmeta", "_corig", "_cpool", "_cvol", "_imeta", "_iorig", "_mimage", "_mlog",
	"_pmspare", "_rimage", "_rmeta", "_tdata", "_tmeta", "_vdata", "_vdo", "_vorigin", "_wcorig"}

// ValidLVMName accepts a new volume group or logical volume name: a lowercase
// subset of LVM's rules, without the parts LVM reserves.
func ValidLVMName(n string) bool {
	if !lvmNameRE.MatchString(n) || strings.HasPrefix(n, "snapshot") || strings.HasPrefix(n, "pvmove") {
		return false
	}
	for _, r := range lvmReserved {
		if strings.Contains(n, r) {
			return false
		}
	}
	return true
}

// LVMProfiles are the RAID types lvm.raid.create builds, with their minimum
// number of disks (lvmraid(7)).
var LVMProfiles = map[string]int{"raid1": 2, "raid5": 3, "raid6": 5, "raid10": 4}

// MaxLVMDisks bounds one create.
const MaxLVMDisks = 16

func lvmDevices(all []string) string { return strings.Join(all, ",") }

// lvmGeometry is the lvcreate geometry of profile over n disks.
func lvmGeometry(profile string, n int) []string {
	switch profile {
	case "raid1":
		return []string{"-m", strconv.Itoa(n - 1)}
	case "raid5":
		return []string{"-i", strconv.Itoa(n - 1)}
	case "raid6":
		return []string{"-i", strconv.Itoa(n - 2)}
	case "raid10":
		return []string{"-i", strconv.Itoa(n / 2), "-m", "1"}
	}
	return nil
}

func pvcreateArgv(all, pvs []string) []string {
	return append([]string{"lvm", "pvcreate", "--devices", lvmDevices(all), "--yes", "--"}, pvs...)
}

func vgcreateArgv(all []string, vg string, pvs []string) []string {
	return append([]string{"lvm", "vgcreate", "--devices", lvmDevices(all), "--addtag", LVMTag, "-s", "4m", "--", vg}, pvs...)
}

func vgextendArgv(all []string, vg, pv string) []string {
	return []string{"lvm", "vgextend", "--devices", lvmDevices(all), "--", vg, pv}
}

func lvcreateRAIDArgv(all []string, profile string, extents uint64, lv, vg string, pvs []string) []string {
	a := []string{"lvm", "lvcreate", "--devices", lvmDevices(all), "--yes", "--type", profile}
	a = append(a, lvmGeometry(profile, len(pvs))...)
	a = append(a, "-l", strconv.FormatUint(extents, 10), "-n", lv, "--", vg)
	return append(a, pvs...)
}

func lvcreateCacheArgv(all []string, extents uint64, lv, vg, pv string) []string {
	return []string{"lvm", "lvcreate", "--devices", lvmDevices(all), "--yes", "-l", strconv.FormatUint(extents, 10), "-n", lv + "_ssd", "--", vg, pv}
}

func lvconvertCacheArgv(all []string, vg, lv, mode string) []string {
	return []string{"lvm", "lvconvert", "--devices", lvmDevices(all), "--yes", "--type", "cache", "--cachevol", vg + "/" + lv + "_ssd", "--cachemode", mode, "--", vg + "/" + lv}
}

func pvsArgv(all []string) []string {
	return []string{"lvm", "pvs", "--devices", lvmDevices(all), "--reportformat", "json", "--units", "b", "--nosuffix", "-o", "pv_name,vg_name,pv_pe_count,pv_uuid"}
}

func vgNamesArgv() []string {
	return []string{"lvm", "vgs", "--reportformat", "json", "-o", "vg_name"}
}

// pvsDiscoveryArgv lists PVs as LVM finds them by itself (the devices file
// when the host uses one), not through --devices.
func pvsDiscoveryArgv() []string {
	return []string{"lvm", "pvs", "--reportformat", "json", "--units", "b", "--nosuffix", "-o", "pv_name,vg_name,pv_pe_count,pv_uuid"}
}

// lvsArgv lists every LV of the group, hidden ones too (-a): the RAID images
// and, for a cached volume, its RAID origin and cache volume.
func lvsArgv(all []string, vg string) []string {
	return []string{"lvm", "lvs", "--devices", lvmDevices(all), "-a", "--reportformat", "json", "--units", "b", "--nosuffix", "-o", "lv_name,segtype,lv_size,lv_uuid,cache_mode,devices", "--", vg}
}

func devicesFileArgv() []string {
	return []string{"lvm", "lvmconfig", "--typeconfig", "full", "devices/use_devicesfile"}
}

func addDevArgv(pv string) []string { return []string{"lvm", "lvmdevices", "--adddev", pv} }

// validLVMDevices checks a --devices value: 1..MaxLVMDisks+1 distinct whole-disk by-id paths.
func validLVMDevices(v string) ([]string, bool) {
	all := strings.Split(v, ",")
	if len(all) == 0 || len(all) > MaxLVMDisks+1 {
		return nil, false
	}
	seen := map[string]bool{}
	for _, d := range all {
		if !ValidWholeDiskByID(d) || seen[d] {
			return nil, false
		}
		seen[d] = true
	}
	return all, true
}

// subset reports whether every operand is one of the --devices list.
func subset(ops, all []string) bool {
	if len(ops) == 0 {
		return false
	}
	seen := map[string]bool{}
	for _, o := range ops {
		if !slices.Contains(all, o) || seen[o] {
			return false
		}
		seen[o] = true
	}
	return true
}

// validLVMArgv is the LVM part of ValidArgv:
//
//	lvm pvcreate --devices <D> --yes -- <by-id>...
//	lvm vgcreate --devices <D> --addtag homelab-control -s 4m -- <vg> <by-id>...
//	lvm vgextend --devices <D> -- <vg> <by-id>
//	lvm lvcreate --devices <D> --yes --type raid1|raid5|raid6|raid10 <geometry> -l <n> -n <lv> -- <vg> <by-id>...
//	lvm lvcreate --devices <D> --yes -l <n> -n <lv>_ssd -- <vg> <by-id>
//	lvm lvconvert --devices <D> --yes --type cache --cachevol <vg>/<lv>_ssd --cachemode writethrough|writeback -- <vg>/<lv>
//	lvm pvs --devices <D> --reportformat json --units b --nosuffix -o pv_name,vg_name,pv_pe_count,pv_uuid
//	lvm vgs --reportformat json -o vg_name
//	lvm lvs --devices <D> --reportformat json --units b --nosuffix -o lv_name,segtype,lv_size,lv_uuid,cache_mode -- <vg>
//	lvm lvmconfig --typeconfig full devices/use_devicesfile
//	lvm lvmdevices --adddev <by-id>
//
// where <D> is a comma list of whole-disk by-id paths and every operand is in it.
func validLVMArgv(a []string) bool {
	if len(a) < 2 || a[0] != "lvm" {
		return false
	}
	switch a[1] {
	case "vgs":
		return slices.Equal(a, vgNamesArgv())
	case "lvmconfig":
		return slices.Equal(a, devicesFileArgv())
	case "pvs":
		if slices.Equal(a, pvsDiscoveryArgv()) {
			return true
		}
	case "lvmdevices":
		return len(a) == 4 && a[2] == "--adddev" && ValidWholeDiskByID(a[3])
	}
	if len(a) < 4 || a[2] != "--devices" {
		return false
	}
	all, ok := validLVMDevices(a[3])
	if !ok {
		return false
	}
	rest := a[4:]
	switch a[1] {
	case "pvcreate":
		return len(rest) >= 3 && rest[0] == "--yes" && rest[1] == "--" && subset(rest[2:], all)
	case "vgcreate":
		return len(rest) >= 7 && slices.Equal(rest[:5], []string{"--addtag", LVMTag, "-s", "4m", "--"}) &&
			ValidLVMName(rest[5]) && subset(rest[6:], all)
	case "vgextend":
		return len(rest) == 3 && rest[0] == "--" && ValidLVMName(rest[1]) && subset(rest[2:], all)
	case "pvs":
		return slices.Equal(a, pvsArgv(all))
	case "lvs":
		return len(a) == 14 && ValidLVMName(a[13]) && slices.Equal(a, lvsArgv(all, a[13]))
	case "lvconvert":
		if len(rest) != 9 {
			return false
		}
		vg, lv, ok := strings.Cut(rest[8], "/")
		return ok && ValidLVMName(vg) && ValidLVMName(lv) && (rest[6] == "writethrough" || rest[6] == "writeback") &&
			slices.Equal(a, lvconvertCacheArgv(all, vg, lv, rest[6]))
	case "lvcreate":
		return validLVCreate(a, all, rest)
	}
	return false
}

func validLVCreate(a, all, rest []string) bool {
	if len(rest) < 2 || rest[0] != "--yes" {
		return false
	}
	// Cache volume: --yes -l <n> -n <lv>_ssd -- <vg> <by-id>
	if rest[1] == "-l" {
		if len(rest) != 8 || !lvmNumberRE.MatchString(rest[2]) {
			return false
		}
		lv, ok := strings.CutSuffix(rest[4], "_ssd")
		n, _ := strconv.ParseUint(rest[2], 10, 64)
		return ok && ValidLVMName(lv) && ValidLVMName(rest[6]) && subset(rest[7:], all) &&
			slices.Equal(a, lvcreateCacheArgv(all, n, lv, rest[6], rest[7]))
	}
	// RAID: --yes --type <profile> <geometry> -l <n> -n <lv> -- <vg> <by-id>...
	if rest[1] != "--type" || len(rest) < 3 {
		return false
	}
	profile := rest[2]
	if _, ok := LVMProfiles[profile]; !ok {
		return false
	}
	i := slices.Index(rest, "--")
	if i < 0 || i+2 > len(rest) {
		return false
	}
	pvs := rest[i+2:]
	if len(pvs) < LVMProfiles[profile] || (profile == "raid10" && len(pvs)%2 != 0) || !subset(pvs, all) {
		return false
	}
	// rest[i-4..i-1] is -l <n> -n <lv>.
	if i < 4 || !lvmNumberRE.MatchString(rest[i-3]) {
		return false
	}
	n, _ := strconv.ParseUint(rest[i-3], 10, 64)
	lv, vg := rest[i-1], rest[i+1]
	return ValidLVMName(lv) && ValidLVMName(vg) && slices.Equal(a, lvcreateRAIDArgv(all, profile, n, lv, vg, pvs))
}
