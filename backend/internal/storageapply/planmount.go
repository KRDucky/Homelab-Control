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
		p.digest = digest([]string{req.Kind, path, fstabDigest(fstab), m.line})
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
	create, err := host.MountPoint(path)
	if err != nil {
		return plan{}, err
	}
	m.create, m.rdev = create, fact.Rdev
	m.line = ManagedLine(fs, uuid, path, req.Mount.ReadOnly)
	m.after = AppendLine(fstab, m.line)
	p.facts.Rdev, p.facts.FSType, p.facts.FSUUID, p.facts.FstabLine = fact.Rdev, fs, uuid, m.line
	p.digest = digest([]string{req.Kind, string(dev.Kind), dev.Value, req.Device.ByID, fact.Rdev, fs, uuid, path,
		strconv.FormatBool(req.Mount.ReadOnly), strconv.FormatBool(create), fstabDigest(fstab)})
	return p, nil
}

// systemctl runs one systemctl argv from the grammar; ok is exit 0.
func systemctl(ctx context.Context, host Host, args ...string) (bool, string) {
	argv := append([]string{"systemctl"}, args...)
	if !ValidArgv(argv) {
		return false, "outside the helper's grammar"
	}
	exit, _, err := host.Run(ctx, argv, nil, SystemctlTimeout, nil)
	switch {
	case err != nil:
		return false, "could not run or did not finish"
	case exit != 0:
		return false, "exited with status " + strconv.Itoa(exit)
	}
	return true, ""
}

// applyMount changes the mount after a fresh review gave the reviewed digest.
// A mount that does not come up is rolled back: the line is removed and a
// directory the helper made is removed. Nothing is retried.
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
		if ok, why := systemctl(ctx, host, "stop", "--", m.unit); !ok {
			return finish(OutcomeFailed, "systemctl stop "+m.unit+" "+why+"; /etc/fstab was not changed")
		}
		if _, mounted, err := host.MountedAt(m.path); err != nil || mounted {
			return finish(OutcomeFailed, m.path+" is still mounted (a program may be using it); /etc/fstab was not changed")
		}
		if err := host.WriteFstab(m.after); err != nil {
			return finish(OutcomeUncertain, m.path+" was unmounted, but its /etc/fstab line could not be removed, so it mounts again at boot")
		}
		if ok, why := systemctl(ctx, host, "daemon-reload"); !ok {
			return finish(OutcomeUncertain, m.path+" was unmounted and its /etc/fstab line removed, but systemctl daemon-reload "+why)
		}
		return finish(OutcomeSucceeded, m.path+" was unmounted and its /etc/fstab line removed (copy in "+FstabBackup+"). The directory was kept.")
	}

	if m.create {
		if err := host.MakeDir(m.path); err != nil {
			return finish(OutcomeFailed, "the mount point "+m.path+" could not be created; nothing was changed")
		}
	}
	rollback := func(why string) Result {
		_, _ = systemctl(ctx, host, "stop", "--", m.unit)
		if _, mounted, err := host.MountedAt(m.path); err != nil || mounted {
			return finish(OutcomeUncertain, why+"; then "+m.path+" could not be confirmed unmounted, and the /etc/fstab line was left in place")
		}
		if err := host.WriteFstab(m.before); err != nil {
			return finish(OutcomeUncertain, why+"; then /etc/fstab could not be restored (copy in "+FstabBackup+")")
		}
		_, _ = systemctl(ctx, host, "daemon-reload")
		if m.create {
			_ = host.RemoveDir(m.path)
		}
		return finish(OutcomeFailed, why+"; /etc/fstab was restored")
	}
	if err := host.WriteFstab(m.after); err != nil {
		if m.create {
			_ = host.RemoveDir(m.path)
		}
		return finish(OutcomeFailed, "/etc/fstab could not be written; nothing was mounted")
	}
	if ok, why := systemctl(ctx, host, "daemon-reload"); !ok {
		return rollback("systemctl daemon-reload " + why)
	}
	if ok, why := systemctl(ctx, host, "start", "--", m.unit); !ok {
		return rollback("systemctl start " + m.unit + " " + why)
	}
	rdev, mounted, err := host.MountedAt(m.path)
	if err != nil || !mounted || rdev != m.rdev {
		return rollback(fmt.Sprintf("%s did not show the reviewed disk after the mount", m.path))
	}
	return finish(OutcomeSucceeded, m.path+" is mounted and listed in /etc/fstab (copy of the old table in "+FstabBackup+"). It mounts again at boot; a missing disk does not stop the boot.")
}
