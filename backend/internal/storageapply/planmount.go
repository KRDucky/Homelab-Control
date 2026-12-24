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
	"slices"
	"strconv"
	"strings"
	"time"
)

// SystemctlTimeout bounds each systemctl call. The mount line has
// x-systemd.device-timeout=10s, so a missing disk fails well inside it.
var SystemctlTimeout = 30 * time.Second

// mountPlan is the reviewed change of a mount kind.
type mountPlan struct {
	path, unit    string
	before, after string // /etc/fstab
	line          string // added or removed
	create        bool   // the mount point does not exist yet
	rdev          string // the device that must appear at path (mount)
	fs, uuid      string // the filesystem type and UUID the line names (mount)
	readOnly      bool
	byID, key     string // the reviewed disk and identity, checked again after the mount
}

func fstabDigest(text string) string {
	h := sha256.Sum256([]byte(text))
	return hex.EncodeToString(h[:])
}

func reviewMount(host Host, req Request) (plan, error) {
	if req.Version != ProtocolVersion {
		return plan{}, refuse(CodeBadRequest, "unsupported protocol version")
	}
	if req.Mount == nil || !ValidMountPath(req.Mount.Path) || req.Partition != nil {
		return plan{}, refuse(CodeBadRequest, "a mount needs one mount point: one to three plain names under /mnt or /srv")
	}
	path := req.Mount.Path
	fstab, err := host.ReadFstab()
	if err != nil {
		return plan{}, err
	}
	entries, err := ParseFstab(fstab)
	if err != nil {
		return plan{}, refuse(CodePolicy, err.Error()+"; it is not changed")
	}
	if !host.Tooling(req.Kind).RequiredInstalled("systemctl") {
		return plan{}, refuse(CodeUnavailable, "systemctl is not installed in a trusted location")
	}
	p := plan{tool: "systemctl", timeout: SystemctlTimeout}
	m := &mountPlan{path: path, unit: MountUnit(path), before: fstab}
	p.mount = m
	p.facts.MountUnit = m.unit
	if req.Kind == KindUnmount {
		if req.Device != (Device{}) || req.Mount.ReadOnly {
			return plan{}, refuse(CodeBadRequest, "an unmount names only the mount point")
		}
		after, removed, err := RemoveManaged(fstab, path)
		if err != nil {
			return plan{}, err
		}
		m.after, m.line = after, strings.TrimSpace(removed)
		p.facts.FstabLine = m.line
		// Whatever is mounted at path must be the filesystem of the managed
		// line: never stop a filesystem mounted there by hand over it.
		state, mounted, err := host.MountedAt(path)
		if err != nil {
			return plan{}, err
		}
		if mounted {
			f := strings.Fields(m.line) // source, path, type, options...
			if r, ok := host.SpecRdev(f[0]); !ok || r != state.Rdev || state.FSType != f[2] || state.Root != "/" {
				return plan{}, refuse(CodeConflict, "the filesystem mounted at "+path+" is not the one its /etc/fstab line names; unmount it by hand")
			}
		}
		// The digest binds the very mount reviewed (its mount ID, root and
		// options), so one replaced between review and apply refuses.
		p.digest = digest([]string{req.Kind, path, fstabDigest(fstab), m.line, strconv.FormatBool(mounted),
			state.ID, state.Rdev, state.Root, state.FSType, strconv.FormatBool(state.ReadOnly)})
		return p, nil
	}

	dev, err := deviceRef(req.Device)
	if err != nil {
		return plan{}, err
	}
	if !ValidByID(req.Device.ByID) {
		return plan{}, refuse(CodeBadRequest, "a mount needs one by-id path of a disk or partition")
	}
	fact, err := host.Inspect(req.Device.ByID)
	if err != nil {
		return plan{}, err
	}
	if err := gate(host.Tooling(req.Kind), dev, fact, req.Kind); err != nil {
		return plan{}, err
	}
	if fact.Member != "" {
		return plan{}, refuse(CodePolicy, "the disk carries a storage label ("+fact.Member+"); it is mounted through its pool, volume group or array")
	}
	key := identityKey(string(dev.Kind), dev.Value)
	if !slices.Contains(fact.Identities, key) {
		return plan{}, refuse(CodePolicy, "the disk does not report the reviewed "+string(dev.Kind)+" identity; it may have been replaced or relinked")
	}
	if other, shared := fact.Shared[key]; shared {
		return plan{}, refuse(CodePolicy, "another disk ("+other+") reports the same "+string(dev.Kind)+" identity, so the mount cannot be tied to one disk")
	}
	fs, uuid, err := DetectFS(func(off int64) ([]byte, error) { return host.Superblock(req.Device.ByID, off) })
	var r *refusal
	switch {
	case errors.As(err, &r):
		return plan{}, err
	case err != nil:
		return plan{}, refuse(CodePolicy, "the device cannot be mounted here: "+err.Error()+". Format it first")
	}
	for _, e := range entries {
		switch {
		case e.File == path:
			return plan{}, refuse(CodeConflict, path+" is already in /etc/fstab (line "+strconv.Itoa(e.Line)+")")
		case strings.EqualFold(strings.Trim(strings.TrimPrefix(e.Spec, "UUID="), `"`), uuid) && strings.HasPrefix(e.Spec, "UUID="):
			return plan{}, refuse(CodeConflict, "this filesystem is already in /etc/fstab (line "+strconv.Itoa(e.Line)+")")
		}
		if r, ok := host.SpecRdev(e.Spec); ok && r == fact.Rdev {
			return plan{}, refuse(CodeConflict, "this disk is already in /etc/fstab (line "+strconv.Itoa(e.Line)+")")
		}
	}
	// systemd mounts the device the UUID link names. It must name the
	// reviewed device: a clone with the same UUID could be mounted instead.
	if r, ok := host.SpecRdev("UUID=" + uuid); !ok || r != fact.Rdev {
		return plan{}, refuse(CodeConflict, "the filesystem UUID "+uuid+" does not lead to this disk (another disk may hold a copy of the filesystem), so the mount cannot be tied to it")
	}
	if err := uniqueUUID(host, uuid, fact.Rdev); err != nil {
		return plan{}, err
	}
	create, err := host.MountPoint(path)
	if err != nil {
		return plan{}, err
	}
	m.create, m.rdev, m.fs, m.uuid, m.readOnly, m.byID, m.key = create, fact.Rdev, fs, uuid, req.Mount.ReadOnly, req.Device.ByID, key
	m.line = ManagedLine(fs, uuid, path, req.Mount.ReadOnly)
	m.after = AppendLine(fstab, m.line)
	p.facts.Rdev, p.facts.FSType, p.facts.FSUUID, p.facts.FstabLine = fact.Rdev, fs, uuid, m.line
	p.digest = digest([]string{req.Kind, string(dev.Kind), dev.Value, req.Device.ByID, fact.Rdev, fs, uuid, path,
		strconv.FormatBool(req.Mount.ReadOnly), strconv.FormatBool(create), fstabDigest(fstab)})
	return p, nil
}

// ctlResult is how one systemctl call ended.
type ctlResult struct {
	ok      bool
	why     string
	timeout bool // it ran past SystemctlTimeout: its job may still run
}

// systemctl runs one systemctl argv from the grammar, after recording it in
// the journal (C-3-6). ok is exit 0.
func systemctl(ctx context.Context, host Host, args ...string) ctlResult {
	argv := append([]string{"systemctl"}, args...)
	if !ValidArgv(argv) {
		return ctlResult{why: "outside the helper's grammar"}
	}
	StepLog(strings.Join(argv, " "))
	exit, _, err := host.Run(ctx, argv, nil, SystemctlTimeout, nil)
	switch {
	case errors.Is(err, ErrTimeout):
		return ctlResult{why: "did not finish in time (its job may still complete)", timeout: true}
	case err != nil:
		return ctlResult{why: "could not run"}
	case exit != 0:
		return ctlResult{why: "exited with status " + strconv.Itoa(exit)}
	}
	return ctlResult{ok: true}
}

// applyMount changes the mount after a fresh review gave the reviewed digest.
// A mount that does not come up, or comes up wrong, is rolled back: the line
// is removed and a directory the helper made is removed. Nothing is retried.
// Failed means nothing changed; every case the helper cannot confirm is
// uncertain. Each step is in the journal before it runs (C-3-6).
func applyMount(ctx context.Context, host Host, req Request, p plan) Result {
	m := p.mount
	started := time.Now().UTC()
	out := Result{Version: ProtocolVersion, Facts: p.facts, Digest: p.digest, StartedAt: &started}
	finish := func(outcome, msg string) Result {
		finished := time.Now().UTC()
		out.Outcome, out.Message, out.FinishedAt = outcome, msg, &finished
		return out
	}
	if req.Kind == KindUnmount {
		return applyUnmount(ctx, host, m, finish)
	}

	dirID := ""
	if m.create {
		StepLog("mkdir " + m.path)
		id, err := host.MakeDir(m.path)
		switch {
		case errors.Is(err, errDirLeft):
			return finish(OutcomeUncertain, "the mount point "+m.path+" was created but could not be set up, and could not be removed again; /etc/fstab was not changed")
		case err != nil:
			return finish(OutcomeFailed, "the mount point "+m.path+" could not be created; nothing was changed")
		}
		dirID = id
	}
	removeDir := func() string {
		if !m.create {
			return ""
		}
		StepLog("rmdir " + m.path)
		if err := host.RemoveDir(m.path, dirID); err != nil {
			return "the directory " + m.path + " it made could not be removed"
		}
		return ""
	}
	// restore puts /etc/fstab back (keeping the backup the forward change made)
	// and removes the directory before start or after a verified stop.
	restore := func(why, status string) Result {
		StepLog("restore /etc/fstab")
		var left []string
		switch err := host.RestoreFstab(m.after, m.before); {
		case errors.Is(err, errFstabChanged):
			left = append(left, "/etc/fstab had been changed by someone else, so its new line was left in place")
			if d := removeDir(); d != "" {
				left = append(left, d)
			}
			return finish(OutcomeUncertain, why+"; "+strings.Join(left, ", and "))
		case errors.Is(err, errFstabUnsynced):
			left = append(left, "that could not be flushed to disk")
		case err != nil:
			return finish(OutcomeUncertain, why+"; then /etc/fstab could not be restored (copy in "+FstabBackup+")")
		}
		if r := systemctl(ctx, host, "daemon-reload"); !r.ok {
			left = append(left, "systemctl daemon-reload "+r.why)
		}
		if d := removeDir(); d != "" {
			left = append(left, d)
		}
		if len(left) > 0 {
			return finish(OutcomeUncertain, why+"; /etc/fstab was restored, but "+strings.Join(left, ", and "))
		}
		return finish(OutcomeFailed, why+"; /etc/fstab was restored and "+status)
	}
	undo := func(why string) Result {
		return restore(why, "nothing was mounted")
	}
	// rollback is for after systemctl start: it stops the unit, and undoes
	// the rest only once nothing is mounted at path. A start that ran past
	// its time or mounted the wrong thing stays uncertain even when
	// everything is undone.
	rollback := func(why string, uncertain bool) Result {
		var left []string
		if r := systemctl(ctx, host, "stop", "--", m.unit); !r.ok {
			left = append(left, "systemctl stop "+r.why)
		}
		if _, mounted, err := host.MountedAt(m.path); err != nil || mounted {
			return finish(OutcomeUncertain, why+"; then "+m.path+" could not be confirmed unmounted, and the /etc/fstab line was left in place")
		}
		res := restore(why, "nothing remains mounted at "+m.path)
		if len(left) == 0 && !uncertain {
			return res
		}
		msg := res.Message
		if len(left) > 0 {
			msg += "; " + strings.Join(left, ", and ")
		}
		return finish(OutcomeUncertain, msg)
	}

	StepLog("write /etc/fstab: add " + m.line)
	if err := host.WriteFstab(m.before, m.after); errors.Is(err, errFstabUnsynced) {
		return undo("the new /etc/fstab could not be flushed to disk")
	} else if err != nil {
		why := "/etc/fstab could not be written; nothing was mounted"
		if errors.Is(err, errFstabChanged) {
			why = "/etc/fstab was changed by someone else since the review; nothing was mounted"
		}
		if left := removeDir(); left != "" {
			return finish(OutcomeUncertain, why+"; "+left)
		}
		return finish(OutcomeFailed, why)
	}
	if r := systemctl(ctx, host, "daemon-reload"); !r.ok {
		return undo("systemctl daemon-reload " + r.why)
	}
	// Last checks before systemd mounts: the mount point is still a plain
	// empty directory under trusted parents that exists, the UUID still
	// leads to the reviewed device, and no other device carries it.
	create, err := host.MountPoint(m.path)
	if err != nil {
		return undo(m.path + " could not be checked before the mount: " + err.Error())
	}
	if create {
		return undo(m.path + " changed before the mount")
	}
	if r, ok := host.SpecRdev("UUID=" + m.uuid); !ok || r != m.rdev {
		return undo("the filesystem UUID no longer leads to the reviewed disk")
	}
	if err := uniqueUUID(host, m.uuid, m.rdev); err != nil {
		return undo(err.Error())
	}
	if r := systemctl(ctx, host, "start", "--", m.unit); !r.ok {
		return rollback("systemctl start "+m.unit+" "+r.why, r.timeout)
	}
	state, mounted, err := host.MountedAt(m.path)
	switch {
	case err != nil:
		return rollback(m.path+" could not be verified after systemctl start: "+err.Error(), true)
	case !mounted:
		return rollback(m.path+" did not show a mount after systemctl start", false)
	case state.Rdev != m.rdev:
		return rollback(m.path+" showed another device than the reviewed disk after the mount", true)
	case state.FSType != m.fs || state.ReadOnly != m.readOnly:
		return rollback(fmt.Sprintf("%s was mounted as %s (read-only %v), not as the reviewed %s (read-only %v)", m.path, state.FSType, state.ReadOnly, m.fs, m.readOnly), true)
	}
	if fact, err := host.Inspect(m.byID); err != nil || fact.Rdev != m.rdev || !slices.Contains(fact.Identities, m.key) {
		return rollback("the disk no longer reports the reviewed identity after the mount", true)
	} else if _, shared := fact.Shared[m.key]; shared {
		return rollback("another disk reports the reviewed identity after the mount", true)
	}
	return finish(OutcomeSucceeded, m.path+" is mounted and listed in /etc/fstab (copy of the old table in "+FstabBackup+"). It mounts again at boot; a missing disk does not stop the boot.")
}

// applyUnmount stops the mount unit, then removes the line. A systemctl
// failure is checked against mountinfo: still mounted is a failure with
// nothing changed, unless the stop ran past its time (its job may still
// unmount); anything the helper cannot confirm is uncertain.
func applyUnmount(ctx context.Context, host Host, m *mountPlan, finish func(string, string) Result) Result {
	if r := systemctl(ctx, host, "stop", "--", m.unit); !r.ok {
		switch _, mounted, err := host.MountedAt(m.path); {
		case err != nil:
			return finish(OutcomeUncertain, "systemctl stop "+m.unit+" "+r.why+", and the mounts could not be read; /etc/fstab was not changed")
		case mounted && r.timeout:
			return finish(OutcomeUncertain, "systemctl stop "+m.unit+" "+r.why+"; "+m.path+" was still mounted when checked, but may yet be unmounted. /etc/fstab was not changed")
		case mounted:
			return finish(OutcomeFailed, "systemctl stop "+m.unit+" "+r.why+"; "+m.path+" is still mounted and /etc/fstab was not changed")
		default:
			return finish(OutcomeUncertain, "systemctl stop "+m.unit+" "+r.why+", but "+m.path+" is no longer mounted. /etc/fstab was not changed, so it mounts again at boot")
		}
	}
	switch _, mounted, err := host.MountedAt(m.path); {
	case err != nil:
		return finish(OutcomeUncertain, "after systemctl stop the mounts could not be read; /etc/fstab was not changed")
	case mounted:
		return finish(OutcomeFailed, m.path+" is still mounted (a program may be using it); /etc/fstab was not changed")
	}
	StepLog("write /etc/fstab: remove " + m.line)
	unsynced := false
	switch err := host.WriteFstab(m.before, m.after); {
	case errors.Is(err, errFstabUnsynced):
		unsynced = true
	case errors.Is(err, errFstabChanged):
		return finish(OutcomeUncertain, m.path+" was unmounted, but /etc/fstab had been changed by someone else, so its line was not removed and it mounts again at boot")
	case err != nil:
		return finish(OutcomeUncertain, m.path+" was unmounted, but its /etc/fstab line could not be removed, so it mounts again at boot")
	}
	var left []string
	if unsynced {
		left = append(left, "that could not be flushed to disk (after a power loss the line may be back)")
	}
	if r := systemctl(ctx, host, "daemon-reload"); !r.ok {
		left = append(left, "systemctl daemon-reload "+r.why)
	}
	if len(left) > 0 {
		return finish(OutcomeUncertain, m.path+" was unmounted and its /etc/fstab line removed, but "+strings.Join(left, ", and "))
	}
	return finish(OutcomeSucceeded, m.path+" was unmounted and its /etc/fstab line removed (copy in "+FstabBackup+"). The directory was kept.")
}

// uniqueUUID refuses a mount whose filesystem UUID another block device also
// carries (a cloned disk): the fstab line names the UUID, and at boot udev
// may link the copy instead of the reviewed disk.
func uniqueUUID(host Host, uuid, rdev string) error {
	holders, err := host.UUIDHolders(uuid)
	if err != nil {
		return err
	}
	for _, h := range holders {
		if h != rdev {
			return refuse(CodeConflict, "another block device ("+h+") carries the same filesystem UUID "+uuid+"; at boot it could be mounted instead. Give one of them a new UUID first")
		}
	}
	if !slices.Contains(holders, rdev) {
		return refuse(CodeConflict, "the reviewed disk was not found among the devices that hold the filesystem UUID "+uuid)
	}
	return nil
}
