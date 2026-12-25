// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package storageapply

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"homelab-control/backend/internal/partplan"
	"homelab-control/backend/internal/storagecap"
)

// StepLog records each step of a multi-step kind before it runs. The helper
// binary sends it to the journal (ADR 0019 C-3-6); tests leave it silent.
var StepLog = func(string) {}

// ErrTimeout is what Host.Run returns when a command ran past its budget.
var ErrTimeout = errors.New("timeout")

// Host is the helper's I/O. The helper implements it on the real host; tests
// use a fake.
type Host interface {
	MountFS
	// Inspect reads one by-id path now (see Disks.Inspect).
	Inspect(byID string) (DeviceFact, error)
	// Geometry reads a disk's logical block size and size in bytes.
	Geometry(rdev string) (sector, bytes uint64, err error)
	// Tooling reports whether the kind's tool is installed.
	Tooling(kind string) storagecap.Tooling
	// Pin opens byID for the write and checks it is still rdev and that no
	// other program has it or one of related open (see Disks.Pin).
	Pin(byID, rdev string, related []string) (*os.File, error)
	// DevExists reports whether /dev/<name> exists. LVM refuses a volume
	// group with such a name, but only after pvcreate has written.
	DevExists(name string) (bool, error)
	// Run executes one ValidArgv command with stdin on the pinned device dev,
	// which the command reaches as /dev/fd/3 in place of the by-id path. err is
	// set only when the command could not be started or did not finish
	// (ErrTimeout).
	Run(ctx context.Context, argv []string, stdin []byte, timeout time.Duration, dev *os.File) (exit int, out []byte, err error)
}

// Command budgets, independent of the request context.
var (
	PartitionTimeout = 2 * time.Minute
	MkfsTimeout      = 8 * time.Minute
	ReadBackTimeout  = 30 * time.Second // sfdisk --json after a GPT write
)

// plan is one reviewed action.
type plan struct {
	facts   Facts
	argv    []string
	stdin   []byte
	rows    []partplan.Row // the GPT read back must equal these
	digest  string
	tool    string // the command name in messages
	timeout time.Duration
	related []string // device numbers no other program may have open (Pin)
	mount   *mountPlan
	lvm     *lvmPlan
	key     string // identityKey of the reviewed identity, checked again after the write
	extent  string // the reviewed partition start and size ("" for a whole disk), checked again after the write
}

// Review re-reads the disk and returns the facts and digest of the action,
// or a refusal. Nothing is written.
func Review(host Host, req Request) Result {
	p, err := review(host, req)
	if err != nil {
		return refused(err)
	}
	return Result{Version: ProtocolVersion, Facts: p.facts, Digest: p.digest}
}

func refused(err error) Result {
	return Result{Version: ProtocolVersion, Code: RefusalCode(err), Refused: err.Error()}
}

func review(host Host, req Request) (plan, error) {
	if MountKind(req.Kind) {
		return reviewMount(host, req)
	}
	if req.Kind == KindLVMRAIDCreate {
		return reviewLVM(host, req)
	}
	if req.Version != ProtocolVersion {
		return plan{}, refuse(CodeBadRequest, "unsupported protocol version")
	}
	dev, err := deviceRef(req.Device)
	if err != nil {
		return plan{}, err
	}
	var p plan
	switch req.Kind {
	case KindPartitionGPT:
		if req.Partition == nil || !ValidWholeDiskByID(req.Device.ByID) {
			return plan{}, refuse(CodeBadRequest, "a GPT write needs a whole-disk by-id path and a layout")
		}
		p.argv, p.tool, p.timeout = gptArgv(req.Device.ByID), "sfdisk", PartitionTimeout
	case KindMkfsExt4, KindMkfsXFS, KindMkfsBtrfs:
		if req.Partition != nil || !ValidByID(req.Device.ByID) {
			return plan{}, refuse(CodeBadRequest, "a format needs one by-id path and nothing else")
		}
		tool := MkfsTool(req.Kind)
		if pkg := missingTool(host.Tooling(req.Kind), tool); pkg != "" {
			return plan{}, refuse(CodeUnavailable, tool+" is not installed in a trusted location. Install the "+pkg+" package")
		}
		p.argv, p.tool, p.timeout = mkfsArgv(tool, req.Device.ByID), tool, MkfsTimeout
	default:
		return plan{}, refuse(CodeBadRequest, "unknown action")
	}
	fact, err := vetDevice(host, req.Kind, dev, req.Device.ByID)
	if err != nil {
		return plan{}, err
	}
	p.facts.Rdev, p.extent, p.related, p.key = fact.Rdev, fact.Extent, fact.Related, identityKey(string(dev.Kind), dev.Value)
	if req.Kind == KindMkfsXFS || req.Kind == KindMkfsBtrfs {
		found, err := Signatures(func(off int64) ([]byte, error) { return host.Superblock(req.Device.ByID, off) })
		if err != nil {
			return plan{}, err
		}
		if len(found) > 0 {
			return plan{}, refuse(CodePolicy, "it holds a "+strings.Join(found, " and ")+" filesystem, and "+MkfsTool(req.Kind)+
				" does not overwrite one. Format it as ext4, or erase the filesystem first")
		}
	}
	// The related devices (partitions, or the parent disk) are what the
	// opener scan checks, so a change to them must change the digest.
	related := slices.Clone(fact.Related)
	slices.Sort(related)
	fields := []string{req.Kind, string(dev.Kind), dev.Value, req.Device.ByID, fact.Rdev, fact.Extent, strings.Join(related, ",")}
	if req.Kind == KindPartitionGPT {
		sector, size, err := host.Geometry(fact.Rdev)
		if err != nil {
			return plan{}, err
		}
		if size != req.Partition.DiskBytes {
			return plan{}, refuse(CodeConflict, "disk_bytes does not match the disk")
		}
		layout := partplan.Request{DiskBytes: size, Parts: req.Partition.Parts}
		script, err := partplan.GPTScript(layout, sector)
		if err != nil {
			return plan{}, refuse(CodeBadRequest, err.Error())
		}
		rows, err := partplan.GPTRows(layout, sector)
		if err != nil {
			return plan{}, refuse(CodeBadRequest, err.Error())
		}
		p.stdin, p.rows = []byte(script), rows
		p.facts.SectorSize, p.facts.DiskBytes = sector, size
		fields = append(fields, strconv.FormatUint(sector, 10), strconv.FormatUint(size, 10), script)
	}
	if !ValidArgv(p.argv) {
		return plan{}, refuse(CodePolicy, "the command is outside the helper's grammar")
	}
	p.digest = digest(fields)
	return p, nil
}

// vetDevice reads one by-id path now and checks it for a write of kind: the
// storagecap gate (block device, unmounted, no holders), no storage label, and
// C-3-1: the disk reports the reviewed identity itself and no other disk
// reports it (multipath, a cloned serial).
func vetDevice(host Host, kind string, dev storagecap.DeviceRef, byID string) (DeviceFact, error) {
	fact, err := host.Inspect(byID)
	if err != nil {
		return DeviceFact{}, err
	}
	if err := gate(host.Tooling(kind), dev, fact, kind); err != nil {
		return DeviceFact{}, err
	}
	if fact.Member != "" {
		return DeviceFact{}, refuse(CodePolicy, "the disk carries a storage label ("+fact.Member+"). Remove it from its pool, volume group or array and clear the label first")
	}
	key := identityKey(string(dev.Kind), dev.Value)
	if !slices.Contains(fact.Identities, key) {
		return DeviceFact{}, refuse(CodePolicy, "the disk does not report the reviewed "+string(dev.Kind)+" identity; it may have been replaced or relinked")
	}
	if other, shared := fact.Shared[key]; shared {
		return DeviceFact{}, refuse(CodePolicy, "another disk ("+other+") reports the same "+string(dev.Kind)+" identity, so the write cannot be tied to one disk")
	}
	return fact, nil
}

func deviceRef(d Device) (storagecap.DeviceRef, error) {
	k := storagecap.IdentityKind(d.IdentityKind)
	if !k.Strongest() || d.IdentityValue == "" || len(d.IdentityValue) > 256 {
		return storagecap.DeviceRef{}, refuse(CodeBadRequest, "persist identity must be wwn, nvme-uuid, or serial")
	}
	return storagecap.DeviceRef{Kind: k, Value: d.IdentityValue}, nil
}

// gate runs the storagecap phase machine on the fresh facts: tooling
// installed, a block device, unmounted, no holders, the extra confirmation
// of the kind acknowledged (the broker took it from the request).
func gate(tool storagecap.Tooling, dev storagecap.DeviceRef, fact DeviceFact, kind string) error {
	var extra []storagecap.ExtraConfirm // a mount destroys nothing: no extra word
	switch kind {
	case KindPartitionGPT:
		extra = []storagecap.ExtraConfirm{storagecap.ConfirmPartition}
	case KindMkfsExt4, KindMkfsXFS, KindMkfsBtrfs, KindLVMRAIDCreate:
		extra = []storagecap.ExtraConfirm{storagecap.ConfirmFormat}
	}
	devs := []storagecap.DeviceRef{dev}
	next := storagecap.Advance(storagecap.Op{
		Phase:          storagecap.PhaseConfirm,
		Tooling:        tool,
		Devices:        devs,
		Extra:          extra,
		Acked:          extra,
		IdentityDigest: storagecap.DigestDevices(devs),
		ObservedDigest: storagecap.DigestDevices(devs),
		PlannedRdev:    []string{fact.Rdev},
		Preflight: []storagecap.DevicePreflight{{
			Device: dev, BlockDevice: fact.BlockDevice, Mounted: fact.Mounted, HasHolders: fact.HasHolders, Rdev: fact.Rdev,
		}},
	})
	if next.Block != "" || next.Phase != storagecap.PhaseExecute {
		msg := next.Reason
		if msg == "" {
			msg = "the disk is not eligible"
		}
		return refuse(CodePolicy, msg)
	}
	return nil
}

func digest(fields []string) string {
	h := sha256.New()
	for _, f := range fields {
		h.Write([]byte(f))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Apply reviews again and runs the action only when the fresh digest equals
// the reviewed one. It never retries. After the command it reads the device
// again, and for a GPT write reads the table back.
func Apply(ctx context.Context, host Host, req Request) Result {
	if req.Mode != ModeApply || req.Digest == "" {
		return refused(refuse(CodeBadRequest, "apply needs the reviewed digest"))
	}
	p, err := review(host, req)
	if err != nil {
		return refused(fmt.Errorf("the disk was not eligible at the moment of the write: %w", err))
	}
	if p.digest != req.Digest {
		message := "the disk changed since it was reviewed"
		switch req.Kind {
		case KindPartitionGPT:
			message = "the disk or partition layout changed since review"
		case KindMountExt4:
			message = "the disk, mount settings or /etc/fstab changed since review"
		case KindUnmount:
			message = "the mount or /etc/fstab changed since review"
		}
		return refused(refuse(CodeConflict, message))
	}
	if p.mount != nil {
		return applyMount(ctx, host, req, p)
	}
	if p.lvm != nil {
		return applyLVM(ctx, host, req, p)
	}
	dev, err := host.Pin(req.Device.ByID, p.facts.Rdev, p.related)
	if err != nil {
		return refused(err)
	}
	defer dev.Close()
	// The pin checked only the device number. Review once more while the
	// device is held open: its number cannot pass to another disk while it is
	// open, so a fresh review that still matches ties the pinned file to the
	// reviewed identity, uniqueness, extent and geometry.
	if again, err := review(host, req); err != nil || again.digest != p.digest {
		return refused(refuse(CodeConflict, "the disk changed while it was being pinned; nothing was written"))
	}
	started := time.Now().UTC()
	exit, _, runErr := host.Run(ctx, p.argv, p.stdin, p.timeout, dev)
	after, afterErr := host.Inspect(req.Device.ByID)
	out := Result{Version: ProtocolVersion, Facts: p.facts, Digest: p.digest, StartedAt: &started}
	if runErr == nil {
		out.ExitCode = &exit
	}
	out.Outcome, out.Message = classify(p, exit, runErr, after, afterErr)
	if out.Outcome == OutcomeSucceeded && req.Kind == KindPartitionGPT {
		if err := readBack(ctx, host, req.Device.ByID, p.rows, dev); err != nil {
			out.Outcome = OutcomeUncertain
			out.Message = "sfdisk exited 0, but the new partition table could not be confirmed: " + err.Error() + ". No filesystem was formatted. Nothing further was run."
		} else {
			out.Partitions = len(p.rows)
			out.Message = fmt.Sprintf("sfdisk exited 0, the device identity still matches the plan, and sfdisk --json reads back the planned table (%d partitions). No filesystem was formatted.", len(p.rows))
		}
	}
	finished := time.Now().UTC()
	out.FinishedAt = &finished
	return out
}

func classify(p plan, exit int, runErr error, after DeviceFact, afterErr error) (string, string) {
	same := afterErr == nil && after.BlockDevice && after.Rdev == p.facts.Rdev && !after.Mounted && !after.HasHolders
	// The device number alone does not tie the result to the reviewed disk: a
	// replaced disk can take the same number. The disk must still report the
	// reviewed identity, and no other disk may report it.
	reports := slices.Contains(after.Identities, p.key)
	_, shared := after.Shared[p.key]
	switch {
	case errors.Is(runErr, ErrTimeout):
		return OutcomeUncertain, p.tool + " did not finish within " + p.timeout.String() + ". The result is not verified. It was not retried."
	case runErr != nil:
		return OutcomeUncertain, p.tool + " could not be started or did not return. The result is not verified. It was not retried."
	case !same && exit == 0:
		return OutcomeUncertain, p.tool + " exited 0, but the device identity could not be read back, so the result is not verified."
	case !same:
		return OutcomeUncertain, p.tool + " failed and the device identity could not be read back, so the result is not verified."
	case !reports && exit == 0:
		return OutcomeUncertain, p.tool + " exited 0, but the disk no longer reports the reviewed identity as its own, so the result is not verified."
	case !reports:
		return OutcomeUncertain, p.tool + " failed and the disk no longer reports the reviewed identity as its own, so the result is not verified."
	case after.Extent != p.extent && exit == 0:
		return OutcomeUncertain, p.tool + " exited 0, but the partition no longer has the reviewed start and size, so the result is not verified."
	case after.Extent != p.extent:
		return OutcomeUncertain, p.tool + " failed and the partition no longer has the reviewed start and size, so the result is not verified."
	case shared && exit == 0:
		return OutcomeUncertain, p.tool + " exited 0, but another disk also reports the reviewed identity, so the result cannot be tied to one disk and is not verified."
	case shared:
		return OutcomeUncertain, p.tool + " failed, and another disk also reports the reviewed identity, so the result cannot be tied to one disk and is not verified."
	case exit != 0:
		return OutcomeUncertain, fmt.Sprintf("%s exited with status %d. The disk may already have been written. Nothing further was run.", p.tool, exit)
	case strings.HasPrefix(p.tool, "mkfs."):
		return OutcomeSucceeded, p.tool + " exited 0 and the device identity still matches the plan. The superblock was not read back."
	default:
		return OutcomeSucceeded, p.tool + " exited 0 and the device identity still matches the plan."
	}
}

func readBack(ctx context.Context, host Host, byID string, want []partplan.Row, dev *os.File) error {
	argv := gptReadArgv(byID)
	if !ValidArgv(argv) {
		return errors.New("the read-back is outside the helper's grammar")
	}
	exit, out, err := host.Run(ctx, argv, nil, ReadBackTimeout, dev)
	if err != nil {
		return errors.New("sfdisk --json could not run")
	}
	if exit != 0 {
		return fmt.Errorf("sfdisk --json exited with status %d", exit)
	}
	return partplan.CheckSfdiskJSON(out, want)
}

// missingTool names the package that provides the required tool id when the
// probe did not find it installed, and is empty when it is.
func missingTool(t storagecap.Tooling, id string) string {
	for _, it := range t.Required {
		if it.ID == id {
			if it.Installed {
				return ""
			}
			return it.Package
		}
	}
	return id
}
