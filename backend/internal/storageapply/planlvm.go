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
// lvcreate/lvconvert), three reads, and a devices-file entry per disk.
func LVMBudget() time.Duration {
	return 5*LVMStepTimeout + 2*LVMCreateTimeout + (3+MaxLVMDisks+1)*LVMReadTimeout
}

// StepLog records each command before it runs. The helper binary sends it to
// the journal (ADR 0019 C-3-6: a kind with more than one command journals each
// command before it runs).
var StepLog = func(string) {}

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
	fields := []string{req.Kind, l.VG, l.LV, l.Profile, p.lvm.mode}
	keys, rdevs := map[string]bool{}, map[string]bool{}
	add := func(d Device) (lvmDisk, error) {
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
		fields = append(fields, string(ref.Kind), ref.Value, disk.byID, disk.rdev, strconv.FormatUint(disk.pe, 10))
		return disk, nil
	}
	pvs := make([]capacity.LVMPV, 0, len(l.Disks))
	for _, d := range l.Disks {
		disk, err := add(d)
		if err != nil {
			return plan{}, err
		}
		p.lvm.disks = append(p.lvm.disks, disk)
		pvs = append(pvs, capacity.LVMPV{ID: strconv.Itoa(len(pvs)), FreeBytes: disk.pe * LVMExtent})
	}
	if l.Cache != nil {
		disk, err := add(*l.Cache)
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
func checkPVs(host Host, l *lvmPlan) error {
	exit, out, err := lvmRun(host, pvsArgv(l.all), LVMReadTimeout)
	if err != nil || exit != 0 {
		return errors.New("lvm pvs could not read the new physical volumes")
	}
	rows, err := lvmReport[pvRow](out, "pv")
	if err != nil {
		return err
	}
	for _, d := range l.disks {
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
func samePV(host Host, name, rdev string) bool {
	if !strings.HasPrefix(name, "/dev/") || strings.Contains(name, "..") {
		return false
	}
	r, ok, err := rdevOf(name)
	return err == nil && ok && r == rdev
}

func checkLV(host Host, l *lvmPlan) (string, error) {
	exit, out, err := lvmRun(host, lvsArgv(l.all, l.vg), LVMReadTimeout)
	if err != nil || exit != 0 {
		return "", errors.New("lvm lvs could not read the new logical volume")
	}
	rows, err := lvmReport[lvRow](out, "lv")
	if err != nil {
		return "", err
	}
	want := strconv.FormatUint(l.extents*LVMExtent, 10)
	for _, r := range rows {
		if r.Name != l.lv {
			continue
		}
		seg := l.profile
		if l.cache != nil {
			seg = "cache"
		}
		switch {
		case r.Segtype != seg:
			return "", fmt.Errorf("%s is %s, not %s", l.lv, r.Segtype, seg)
		case r.Size != want:
			return "", fmt.Errorf("%s is %s bytes, not %s", l.lv, r.Size, want)
		case l.cache != nil && r.CacheMode != l.mode:
			return "", fmt.Errorf("%s caches in %s mode, not %s", l.lv, r.CacheMode, l.mode)
		}
		return r.UUID, nil
	}
	return "", fmt.Errorf("%s was not found in %s", l.lv, l.vg)
}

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
	run := func(argv []string, timeout time.Duration) error {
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
	if err := checkPVs(host, l); err != nil {
		return stop(fmt.Errorf("the new volume group does not read back as reviewed (%v); no logical volume was created", err))
	}
	if err := addToDevicesFile(host, run, l); err != nil {
		return stop(err)
	}
	for i := 2; i < len(steps); i++ {
		if err := run(steps[i], timeouts[i]); err != nil {
			return stop(err)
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

// addToDevicesFile adds the new PVs to LVM's devices file when the host uses
// one, so the group is seen and activated at boot (the commands ran with
// --devices, which does not update the file).
func addToDevicesFile(host Host, run func([]string, time.Duration) error, l *lvmPlan) error {
	exit, out, err := lvmRun(host, devicesFileArgv(), LVMReadTimeout)
	if err != nil || exit != 0 {
		return errors.New("lvm lvmconfig could not report whether a devices file is used; no logical volume was created")
	}
	if strings.TrimSpace(string(out)) != "use_devicesfile=1" {
		return nil
	}
	for _, d := range l.disks {
		if err := run(addDevArgv(d.byID), LVMReadTimeout); err != nil {
			return err
		}
	}
	if l.cache != nil {
		return run(addDevArgv(l.cache.byID), LVMReadTimeout)
	}
	return nil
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
