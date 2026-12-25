// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package storageapply

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"homelab-control/backend/internal/capacity"
	"homelab-control/backend/internal/storagecap"
)

// LVM command budgets. lvcreate returns before the initial RAID sync, which
// the kernel runs in the background.
var (
	LVMStepTimeout   = 60 * time.Second
	LVMCreateTimeout = 2 * time.Minute
	LVMReadTimeout   = 20 * time.Second
)

// LVMBudget is the longest apply: seven write commands (two of them
// lvcreate/lvconvert), five reads (lvmconfig, pvs for the data disks and
// for the cache, pvs as the host finds them, lvs), a devices-file entry per
// disk, and the open-file check of each disk plus the SSD's second check.
func LVMBudget() time.Duration {
	return 5*LVMStepTimeout + 2*LVMCreateTimeout + (5+MaxLVMDisks+1)*LVMReadTimeout + (MaxLVMDisks+2)*PinBudget()
}

type lvmDisk struct {
	byID, rdev string
	related    []string
	pe         uint64
	key        string // identityKey of the reviewed identity, checked again after the write
}

type lvmPlan struct {
	vg, lv, profile string
	disks           []lvmDisk
	cache           *lvmDisk
	mode            string
	extents         uint64
	all             []string // --devices: every reviewed disk, cache last
}

// lvmProfile maps the helper's profile names to the capacity model.
var lvmProfile = map[string]capacity.Profile{
	"raid1": capacity.LVMRAID1, "raid5": capacity.LVMRAID5, "raid6": capacity.LVMRAID6, "raid10": capacity.LVMRAID10,
}

func lvmRun(host Host, argv []string, timeout time.Duration) (int, []byte, error) {
	if !ValidArgv(argv) {
		return -1, nil, errors.New("outside the helper's grammar")
	}
	return host.Run(context.Background(), argv, nil, timeout, nil)
}

// existingVGs lists the volume groups LVM sees now.
func existingVGs(host Host) ([]string, error) {
	exit, out, err := lvmRun(host, vgNamesArgv(), LVMReadTimeout)
	if err != nil || exit != 0 {
		return nil, refuse(CodeUnavailable, "the existing volume groups could not be read (lvm vgs)")
	}
	var r struct {
		Report []struct {
			VG []struct {
				Name string `json:"vg_name"`
			} `json:"vg"`
		} `json:"report"`
	}
	if json.Unmarshal(out, &r) != nil {
		return nil, refuse(CodeUnavailable, "lvm vgs answered something unexpected")
	}
	var names []string
	for _, rep := range r.Report {
		for _, v := range rep.VG {
			names = append(names, v.Name)
		}
	}
	return names, nil
}

// vetLVMDisk checks one blank whole disk for an LVM create and returns its
// extent count as a new PV.
func vetLVMDisk(host Host, kind string, d Device) (lvmDisk, storagecap.DeviceRef, error) {
	ref, err := deviceRef(d)
	if err != nil {
		return lvmDisk{}, ref, err
	}
	if !ValidWholeDiskByID(d.ByID) {
		return lvmDisk{}, ref, refuse(CodeBadRequest, "each disk must be named by a whole-disk by-id path")
	}
	fact, err := vetDevice(host, kind, ref, d.ByID)
	if err != nil {
		return lvmDisk{}, ref, fmt.Errorf("%s: %w", d.ByID, err)
	}
	if len(fact.Related) != 0 {
		return lvmDisk{}, ref, refuse(CodePolicy, d.ByID+" has partitions; volume groups are built on whole blank disks")
	}
	if fact.Signature != "" {
		return lvmDisk{}, ref, refuse(CodePolicy, d.ByID+" holds "+fact.Signature+"; volume groups are built on blank disks. Erase it first")
	}
	_, size, err := host.Geometry(fact.Rdev)
	if err != nil {
		return lvmDisk{}, ref, err
	}
	if size <= lvmPEStart+2*LVMExtent {
		return lvmDisk{}, ref, refuse(CodePolicy, d.ByID+" is too small for a physical volume")
	}
	return lvmDisk{byID: d.ByID, rdev: fact.Rdev, related: fact.Related, pe: (size - lvmPEStart) / LVMExtent,
		key: identityKey(string(ref.Kind), ref.Value)}, ref, nil
}

func reviewLVM(host Host, req Request) (plan, error) {
	if req.Version != ProtocolVersion {
		return plan{}, refuse(CodeBadRequest, "unsupported protocol version")
	}
	l := req.LVM
	if l == nil || req.Device != (Device{}) || req.Partition != nil || req.Mount != nil {
		return plan{}, refuse(CodeBadRequest, "an LVM create names its disks, the profile and the names, and nothing else")
	}
	if !ValidLVMName(l.VG) || !ValidLVMName(l.LV) {
		return plan{}, refuse(CodeBadRequest, "volume group and logical volume names are 1 to 31 lowercase letters, digits and _, starting with a letter, and not a name LVM reserves")
	}
	min, ok := LVMProfiles[l.Profile]
	if !ok {
		return plan{}, refuse(CodeBadRequest, "profile must be raid1, raid5, raid6 or raid10")
	}
	if len(l.Disks) < min || len(l.Disks) > MaxLVMDisks {
		return plan{}, refuse(CodeBadRequest, fmt.Sprintf("%s needs %d to %d disks", l.Profile, min, MaxLVMDisks))
	}
	if l.Profile == "raid10" && len(l.Disks)%2 != 0 {
		return plan{}, refuse(CodeBadRequest, "raid10 needs an even number of disks")
	}
	if l.Writeback && l.Cache == nil {
		return plan{}, refuse(CodeBadRequest, "writeback is a cache mode; no cache disk was named")
	}
	if !host.Tooling(req.Kind).RequiredInstalled("lvm") {
		return plan{}, refuse(CodeUnavailable, "lvm2 is not installed in a trusted location")
	}
	p := plan{tool: "lvm", lvm: &lvmPlan{vg: l.VG, lv: l.LV, profile: l.Profile, mode: "writethrough"}}
	if l.Writeback {
		p.lvm.mode = "writeback"
	}
	// The digest names how many disks hold data, whether there is a cache,
	// and each disk's role, so a token cannot move a data disk to the cache
	// or the other way round.
	fields := []string{req.Kind, l.VG, l.LV, l.Profile, p.lvm.mode,
		"data=" + strconv.Itoa(len(l.Disks)), "cache=" + strconv.FormatBool(l.Cache != nil)}
	keys, rdevs := map[string]bool{}, map[string]bool{}
	add := func(d Device, role string) (lvmDisk, error) {
		disk, ref, err := vetLVMDisk(host, req.Kind, d)
		if err != nil {
			return disk, err
		}
		key := identityKey(string(ref.Kind), ref.Value)
		if keys[key] || rdevs[disk.rdev] || slices.Contains(p.lvm.all, disk.byID) {
			return disk, refuse(CodeBadRequest, "a disk is named twice")
		}
		keys[key], rdevs[disk.rdev] = true, true
		p.lvm.all = append(p.lvm.all, disk.byID)
		fields = append(fields, role, string(ref.Kind), ref.Value, disk.byID, disk.rdev, strconv.FormatUint(disk.pe, 10))
		return disk, nil
	}
	pvs := make([]capacity.LVMPV, 0, len(l.Disks))
	for _, d := range l.Disks {
		disk, err := add(d, "data")
		if err != nil {
			return plan{}, err
		}
		p.lvm.disks = append(p.lvm.disks, disk)
		pvs = append(pvs, capacity.LVMPV{ID: strconv.Itoa(len(pvs)), FreeBytes: disk.pe * LVMExtent})
	}
	if l.Cache != nil {
		disk, err := add(*l.Cache, "cache")
		if err != nil {
			return plan{}, err
		}
		p.lvm.cache = &disk
	}
	vgs, err := existingVGs(host)
	if err != nil {
		return plan{}, err
	}
	if slices.Contains(vgs, l.VG) {
		return plan{}, refuse(CodeConflict, "a volume group named "+l.VG+" already exists")
	}
	if taken, err := host.DevExists(l.VG); err != nil {
		return plan{}, err
	} else if taken {
		return plan{}, refuse(CodeConflict, "/dev/"+l.VG+" already exists, so LVM would not accept that group name; choose another")
	}
	c, err := capacity.CalculateLVM(capacity.LVMLayout{Profile: lvmProfile[l.Profile], Images: len(l.Disks), PEBytes: LVMExtent, Alloc: "normal", PVs: pvs})
	if err != nil || c.UsablePE == 0 {
		return plan{}, refuse(CodePolicy, "these disks leave no room for a "+l.Profile+" volume")
	}
	p.lvm.extents = c.UsablePE
	facts := &LVMFacts{Extents: c.UsablePE, UsableBytes: c.UsableBytes}
	for _, d := range p.lvm.disks {
		facts.DiskPE = append(facts.DiskPE, d.pe)
	}
	if p.lvm.cache != nil {
		facts.CachePE = p.lvm.cache.pe
	}
	p.facts.LVM = facts
	p.timeout = LVMBudget()
	for _, a := range p.lvm.steps() {
		if !ValidArgv(a) {
			return plan{}, refuse(CodeBadRequest, "the commands fall outside the helper's grammar")
		}
	}
	p.digest = digest(append(fields, strconv.FormatUint(c.UsablePE, 10), strings.Join(vgs, ",")))
	return p, nil
}

func (l *lvmPlan) diskIDs() []string {
	ids := make([]string, len(l.disks))
	for i, d := range l.disks {
		ids[i] = d.byID
	}
	return ids
}

// steps are the write commands in order (reads and the devices file are
// interleaved by applyLVM).
func (l *lvmPlan) steps() [][]string {
	s := [][]string{
		pvcreateArgv(l.all, l.diskIDs()),
		vgcreateArgv(l.all, l.vg, l.diskIDs()),
		lvcreateRAIDArgv(l.all, l.profile, l.extents, l.lv, l.vg, l.diskIDs()),
	}
	if l.cache != nil {
		s = append(s,
			pvcreateArgv(l.all, []string{l.cache.byID}),
			vgextendArgv(l.all, l.vg, l.cache.byID),
			lvcreateCacheArgv(l.all, l.cache.pe, l.lv, l.vg, l.cache.byID),
			lvconvertCacheArgv(l.all, l.vg, l.lv, l.mode))
	}
	return s
}

type pvRow struct {
	Name string `json:"pv_name"`
	VG   string `json:"vg_name"`
	PE   string `json:"pv_pe_count"`
}

type lvRow struct {
	Name      string `json:"lv_name"`
	Segtype   string `json:"segtype"`
	Size      string `json:"lv_size"`
	UUID      string `json:"lv_uuid"`
	CacheMode string `json:"cache_mode"`
	Devices   string `json:"devices"`
}

func lvmReport[T any](out []byte, key string) ([]T, error) {
	var r struct {
		Report []map[string][]T `json:"report"`
	}
	if err := json.Unmarshal(out, &r); err != nil || len(r.Report) == 0 {
		return nil, errors.New("unexpected report")
	}
	return r.Report[0][key], nil
}

// checkPVs reads the new PVs back: each must be in the group with the
// extent count the plan was computed from.
// checkPVs reads the PVs (through --devices, or as LVM finds them by itself
// with discovery) and requires each disk in the group with its extents.
func checkPVs(host Host, l *lvmPlan, disks []lvmDisk, discovery bool) error {
	argv := pvsArgv(l.all)
	if discovery {
		argv = pvsDiscoveryArgv()
	}
	exit, out, err := lvmRun(host, argv, LVMReadTimeout)
	if err != nil || exit != 0 {
		return errors.New("lvm pvs could not read the new physical volumes")
	}
	rows, err := lvmReport[pvRow](out, "pv")
	if err != nil {
		return err
	}
	for _, d := range disks {
		ok := false
		for _, r := range rows {
			if r.VG == l.vg && r.PE == strconv.FormatUint(d.pe, 10) && samePV(host, r.Name, d.rdev) {
				ok = true
			}
		}
		if !ok {
			return fmt.Errorf("%s is not in %s with %d extents", d.byID, l.vg, d.pe)
		}
	}
	return nil
}

// samePV matches a pvs name (a kernel or by-id path) to a reviewed device number.
func samePV(_ Host, name, rdev string) bool { return samePVPath(name, rdev) }

func samePVPath(name, rdev string) bool {
	if !strings.HasPrefix(name, "/dev/") || strings.Contains(name, "..") {
		return false
	}
	r, ok, err := rdevOf(name)
	return err == nil && ok && r == rdev
}

// dataStripes is how many images of a RAID LV carry distinct data: each
// image holds size/dataStripes bytes.
func dataStripes(profile string, n int) uint64 {
	switch profile {
	case "raid5":
		return uint64(n - 1)
	case "raid6":
		return uint64(n - 2)
	case "raid10":
		return uint64(n / 2)
	}
	return 1
}

// checkLV reads the new group's LVs back (lvs -a) and accounts for every
// one: the RAID LV built from exactly its images in order, each image and
// its metadata LV on one reviewed data disk of its own with the image size
// the geometry gives, and for a cache the cache LV over the RAID LV with
// its cache volume on the SSD. A row listed twice, or an LV the plan did not
// create, is refused as a contradictory report.
func checkLV(host Host, l *lvmPlan) (string, error) {
	exit, out, err := lvmRun(host, lvsArgv(l.all, l.vg), LVMReadTimeout)
	if err != nil || exit != 0 {
		return "", errors.New("lvm lvs could not read the new logical volume")
	}
	rows, err := lvmReport[lvRow](out, "lv")
	if err != nil {
		return "", err
	}
	n := len(l.disks)
	raid := l.lv
	if l.cache != nil {
		// A cached volume is a cache LV over the RAID LV, renamed <lv>_corig,
		// with the SSD volume renamed <lv>_ssd_cvol.
		raid = l.lv + "_corig"
	}
	expected := map[string]bool{l.lv: true, raid: true}
	if l.cache != nil {
		expected[l.lv+"_ssd_cvol"] = true
	}
	images := make([]string, n)
	for i := range n {
		images[i] = raid + "_rimage_" + strconv.Itoa(i)
		expected[images[i]], expected[raid+"_rmeta_"+strconv.Itoa(i)] = true, true
	}
	byName := map[string]lvRow{}
	for _, r := range rows {
		name := strings.Trim(r.Name, "[]") // lvs -a brackets hidden LVs
		if _, dup := byName[name]; dup {
			return "", fmt.Errorf("lvs listed %s twice", name)
		}
		if !expected[name] {
			return "", fmt.Errorf("%s holds %s, which was not created here", l.vg, name)
		}
		byName[name] = r
	}
	want := strconv.FormatUint(l.extents*LVMExtent, 10)
	top, ok := byName[l.lv]
	if !ok {
		return "", fmt.Errorf("%s was not found in %s", l.lv, l.vg)
	}
	if l.cache != nil {
		cvol, ok := byName[l.lv+"_ssd_cvol"]
		switch {
		case top.Segtype != "cache":
			return "", fmt.Errorf("%s is %s, not cache", l.lv, top.Segtype)
		case top.Size != want:
			return "", fmt.Errorf("%s is %s bytes, not %s", l.lv, top.Size, want)
		case top.CacheMode != l.mode:
			return "", fmt.Errorf("%s caches in %s mode, not %s", l.lv, top.CacheMode, l.mode)
		case top.Devices != raid+"(0)":
			return "", fmt.Errorf("%s does not cache %s", l.lv, raid)
		case !ok || !onDisk(cvol.Devices, l.cache.rdev):
			return "", fmt.Errorf("the cache of %s is not on the reviewed SSD", l.lv)
		}
	}
	r, ok := byName[raid]
	parts := make([]string, n)
	for i, img := range images {
		parts[i] = img + "(0)"
	}
	switch {
	case !ok:
		return "", fmt.Errorf("the RAID volume %s was not found in %s", raid, l.vg)
	case r.Segtype != l.profile:
		return "", fmt.Errorf("%s is %s, not %s", raid, r.Segtype, l.profile)
	case r.Size != want:
		return "", fmt.Errorf("%s is %s bytes, not %s", raid, r.Size, want)
	case r.Devices != strings.Join(parts, ","):
		return "", fmt.Errorf("%s is not built from its %d images (%s)", raid, n, r.Devices)
	}
	// Each image and its metadata on one reviewed data disk of its own.
	imgSize := strconv.FormatUint(l.extents*LVMExtent/dataStripes(l.profile, n), 10)
	used := map[string]bool{}
	for i, name := range images {
		img, ok := byName[name]
		meta, mok := byName[raid+"_rmeta_"+strconv.Itoa(i)]
		switch {
		case !ok || !mok:
			return "", fmt.Errorf("image %d of %s or its metadata is missing", i, raid)
		case img.Segtype != "linear" || img.Size != imgSize:
			return "", fmt.Errorf("image %d of %s is %s of %s bytes, not linear of %s", i, raid, img.Segtype, img.Size, imgSize)
		}
		found := false
		for _, d := range l.disks {
			if !used[d.rdev] && onDisk(img.Devices, d.rdev) && onDisk(meta.Devices, d.rdev) {
				used[d.rdev], found = true, true
				break
			}
		}
		if !found {
			return "", fmt.Errorf("image %d of %s is not on a reviewed data disk of its own (%s)", i, raid, img.Devices)
		}
	}
	return top.UUID, nil
}

// onDisk reports whether every segment of an lvs devices value
// ("/dev/vdb(1)", comma-separated when split) lies on the device rdev.
func onDisk(devices, rdev string) bool {
	if devices == "" {
		return false
	}
	for _, seg := range strings.Split(devices, ",") {
		name, _, ok := strings.Cut(seg, "(")
		if !ok || !strings.HasSuffix(seg, ")") || !samePVPath(name, rdev) {
			return false
		}
	}
	return true
}

var errRelinked = errors.New("relinked")

func applyLVM(ctx context.Context, host Host, req Request, p plan) Result {
	l := p.lvm
	started := time.Now().UTC()
	out := Result{Version: ProtocolVersion, Facts: p.facts, Digest: p.digest, StartedAt: &started}
	finish := func(outcome, msg string) Result {
		finished := time.Now().UTC()
		out.Outcome, out.Message, out.FinishedAt = outcome, msg, &finished
		return out
	}
	// C-3-1: every disk is pinned and checked for other openers. LVM opens the
	// devices by path itself, so the pins are held open, not passed.
	disks := slices.Clone(l.disks)
	if l.cache != nil {
		disks = append(disks, *l.cache)
	}
	var pins []*os.File
	defer func() {
		for _, f := range pins {
			f.Close()
		}
	}()
	for _, d := range disks {
		f, err := host.Pin(d.byID, d.rdev, d.related)
		if err != nil {
			return refused(err)
		}
		pins = append(pins, f)
	}
	// The pins checked only device numbers. With every disk held open, the
	// numbers cannot pass to other disks, so a fresh review that still
	// matches ties each pinned disk to its reviewed identity and size.
	if again, err := reviewLVM(host, req); err != nil || again.digest != p.digest {
		return refused(refuse(CodeConflict, "a disk changed while the disks were being pinned; nothing was written"))
	}
	done := []string{}
	// LVM opens each disk by its by-id path, not through the pin. Before
	// every command each path must still lead to the device held pinned; a
	// relinked path stops the run before LVM can reach another disk.
	stillPinned := func() error {
		for _, d := range disks {
			if r, ok, err := rdevOf(d.byID); err != nil || !ok || r != d.rdev {
				return fmt.Errorf("%w: %s", errRelinked, d.byID)
			}
		}
		return nil
	}
	run := func(argv []string, timeout time.Duration) error {
		if err := stillPinned(); err != nil {
			return err
		}
		StepLog(strings.Join(argv, " "))
		exit, _, err := host.Run(ctx, argv, nil, timeout, nil)
		switch {
		case errors.Is(err, ErrTimeout):
			return fmt.Errorf("lvm %s did not finish within %s", argv[1], timeout)
		case err != nil:
			return fmt.Errorf("lvm %s could not be started", argv[1])
		case exit != 0:
			return fmt.Errorf("lvm %s exited with status %d", argv[1], exit)
		}
		done = append(done, argv[1])
		return nil
	}
	stop := func(err error) Result {
		if errors.Is(err, errRelinked) {
			msg := strings.TrimPrefix(err.Error(), errRelinked.Error()+": ") + " no longer leads to the pinned disk, so the next LVM command was not run"
			if len(done) == 0 {
				return finish(OutcomeFailed, msg+"; nothing was written.")
			}
			return finish(OutcomeUncertain, msg+". Commands that exited 0 before it: "+strings.Join(done, ", ")+". The volume group may be incomplete. Nothing further was run.")
		}
		if len(done) == 0 {
			return finish(OutcomeUncertain, err.Error()+". It may have written LVM metadata to some disks. Nothing further was run.")
		}
		return finish(OutcomeUncertain, err.Error()+". Commands that exited 0 before it: "+strings.Join(done, ", ")+". The volume group may be incomplete. Nothing further was run.")
	}
	steps := l.steps()
	timeouts := []time.Duration{LVMStepTimeout, LVMStepTimeout, LVMCreateTimeout, LVMStepTimeout, LVMStepTimeout, LVMStepTimeout, LVMCreateTimeout}
	// 5 x step + 2 x create: LVMBudget counts exactly these.
	for i := range 2 {
		if err := run(steps[i], timeouts[i]); err != nil {
			return stop(err)
		}
	}
	if err := checkPVs(host, l, l.disks, false); err != nil {
		return stop(fmt.Errorf("the new volume group does not read back as reviewed (%v); no logical volume was created", err))
	}
	devicesFile, err := usesDevicesFile(host)
	if err != nil {
		return stop(err)
	}
	// Each disk enters the devices file only once it reads back as the PV
	// reviewed: the data disks now, the SSD after its own pvcreate/vgextend.
	if devicesFile {
		for _, d := range l.disks {
			if err := run(addDevArgv(d.byID), LVMReadTimeout); err != nil {
				return stop(err)
			}
		}
	}
	if err := run(steps[2], timeouts[2]); err != nil {
		return stop(err)
	}
	if l.cache != nil {
		// The SSD has waited, untouched, through the data side. Before the
		// first command that writes to it, it is checked again as at review:
		// no other opener, the same identity and size, and still blank.
		f, err := host.Pin(l.cache.byID, l.cache.rdev, l.cache.related)
		if err != nil {
			return stop(fmt.Errorf("the SSD %s is no longer free to use (%v), so it was not touched", l.cache.byID, err))
		}
		pins = append(pins, f)
		if again, _, err := vetLVMDisk(host, req.Kind, *req.LVM.Cache); err != nil || again.rdev != l.cache.rdev || again.pe != l.cache.pe || again.key != l.cache.key {
			why := "it is no longer the reviewed disk"
			if err != nil {
				why = err.Error()
			}
			return stop(fmt.Errorf("the SSD %s changed since the review (%s), so it was not touched", l.cache.byID, why))
		}
		for i := 3; i < 5; i++ {
			if err := run(steps[i], timeouts[i]); err != nil {
				return stop(err)
			}
		}
		if err := checkPVs(host, l, []lvmDisk{*l.cache}, false); err != nil {
			return stop(fmt.Errorf("the SSD does not read back as reviewed (%v); no cache was created", err))
		}
		if devicesFile {
			if err := run(addDevArgv(l.cache.byID), LVMReadTimeout); err != nil {
				return stop(err)
			}
		}
		for i := 5; i < len(steps); i++ {
			if err := run(steps[i], timeouts[i]); err != nil {
				return stop(err)
			}
		}
	}
	// The commands ran with --devices. With a devices file the group must
	// also be found the way the host finds it at boot.
	if devicesFile {
		if err := checkPVs(host, l, disks, true); err != nil {
			return stop(fmt.Errorf("the volume group is not found through the host's devices file (%v), so it may not be activated at boot", err))
		}
	}
	uuid, err := checkLV(host, l)
	if err != nil {
		return stop(fmt.Errorf("the logical volume does not read back as reviewed: %v", err))
	}
	out.Facts.LVM.LVUUID = uuid
	for _, d := range disks {
		if err := stillOurs(host, d); err != nil {
			return finish(OutcomeUncertain, "the volume group and logical volume read back, but "+err.Error()+", so the result is not verified. Nothing further was run.")
		}
	}
	msg := fmt.Sprintf("Volume group %s and %s logical volume %s (%d disks, %d bytes) were created and read back.",
		l.vg, l.profile, l.lv, len(l.disks), l.extents*LVMExtent)
	if l.cache != nil {
		msg += " The SSD is attached as a " + l.mode + " cache."
	}
	return finish(OutcomeSucceeded, msg+" The initial RAID sync runs in the background; redundancy is complete when it finishes.")
}

// usesDevicesFile reports whether the host uses LVM's devices file. The
// commands run with --devices, which does not update the file, so the new
// PVs are added to it for the group to be seen and activated at boot.
func usesDevicesFile(host Host) (bool, error) {
	exit, out, err := lvmRun(host, devicesFileArgv(), LVMReadTimeout)
	if err != nil || exit != 0 {
		return false, errors.New("lvm lvmconfig could not report whether a devices file is used; no logical volume was created")
	}
	// lvmconfig prints the one setting as name=value. Anything but the two
	// known answers is indeterminate, never taken as "no devices file".
	switch strings.TrimSpace(string(out)) {
	case "use_devicesfile=1":
		return true, nil
	case "use_devicesfile=0":
		return false, nil
	}
	return false, errors.New("lvm lvmconfig gave an answer about the devices file that is neither 0 nor 1; no logical volume was created")
}

// stillOurs checks after the write that the disk is the reviewed one: the
// same device number, and it still reports the reviewed identity itself
// with no other disk reporting it. Holders are expected now (the new LV).
func stillOurs(host Host, d lvmDisk) error {
	after, err := host.Inspect(d.byID)
	if err != nil || !after.BlockDevice || after.Rdev != d.rdev {
		return fmt.Errorf("%s could not be read back as the same device", d.byID)
	}
	if !slices.Contains(after.Identities, d.key) {
		return fmt.Errorf("%s no longer reports the reviewed identity as its own", d.byID)
	}
	if _, shared := after.Shared[d.key]; shared {
		return fmt.Errorf("another disk also reports the reviewed identity of %s, so the result cannot be tied to one disk", d.byID)
	}
	return nil
}
