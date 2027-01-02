// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package ops

import (
	"context"
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"homelab-control/backend/internal/broker/proto"
	. "homelab-control/backend/internal/broker/types"
	"homelab-control/backend/internal/storageapply"
	"homelab-control/backend/internal/storagecap"
)

// ext4.format.plan / ext4.format.apply: a quiet mkfs.ext4 of one by-id path,
// run by hc-storage-apply (ADR 0019, kind fs.mkfs.ext4). The broker checks:
//   - persist identity is wwn, nvme-uuid, or serial, and the by-id basename
//     names that same identity (the by-id path is inside the helper's digest);
//   - confirm is exactly [format]; risk is destructive, so a recent password
//     re-entry is required.
// The helper checks, on review, immediately before mkfs and after it: a block
// device, unmounted (including swap and partitions), without holders or
// slaves, mkfs.ext4 installed in a trusted location, and the same device
// number. The only argv is mkfs.ext4 -q -- <by-id>: no -F, no caller options.
// A killed, timed-out, or non-zero mkfs is uncertain and is not retried.

const ext4FormatOpName = "ext4.format"

const ext4FormatAction = "format"

var ext4Write = storageWrite{
	op: ext4FormatOpName, action: ext4FormatAction, kind: storageapply.KindMkfsExt4, verb: "formatted",
	recovery: []string{"Do not retry blindly. The disk may be partially formatted. Inspect it, then review a new plan.",
		"On the host, do not run mkfs again until the device identity and mounts have been checked."},
	budget: storageapply.MkfsTimeout + storageapply.PinBudget() + time.Minute,
}

// formatFilesystems are the filesystems ext4.format can make (S4). The op
// keeps its name; an empty filesystem is ext4, as before the field existed.
// Each has its own helper kind, so a token reviewed for one cannot apply
// another: the helper's digest names the kind.
var formatFilesystems = map[string]struct {
	write storageWrite
	label string
}{
	storageapply.FSExt4:  {ext4Write, "ext4"},
	storageapply.FSXFS:   {withKind(ext4Write, storageapply.KindMkfsXFS), "XFS"},
	storageapply.FSBtrfs: {withKind(ext4Write, storageapply.KindMkfsBtrfs), "Btrfs (one device)"},
}

func withKind(w storageWrite, kind string) storageWrite {
	w.kind = kind
	return w
}

func formatFilesystem(fs string) (string, error) {
	if fs == "" {
		fs = storageapply.FSExt4
	}
	if _, ok := formatFilesystems[fs]; !ok {
		return "", &proto.Error{Code: proto.CodeBadRequest, Message: "filesystem must be ext4, xfs or btrfs"}
	}
	return fs, nil
}

type ext4FormatArgs struct {
	Filesystem    string   `json:"filesystem,omitempty"`
	ByID          string   `json:"by_id"`
	IdentityKind  string   `json:"identity_kind"`
	IdentityValue string   `json:"identity_value"`
	Confirm       []string `json:"confirm"`
}

type ext4FormatApplyArgs struct {
	Filesystem    string   `json:"filesystem,omitempty"`
	ByID          string   `json:"by_id"`
	IdentityKind  string   `json:"identity_kind"`
	IdentityValue string   `json:"identity_value"`
	Confirm       []string `json:"confirm"`
	Token         string   `json:"token"`
}

var (
	ext4SerialRE   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{2,63}$`)
	ext4PartSuffix = regexp.MustCompile(`^-part[1-9][0-9]{0,2}$`) // storageapply.PartSuffix
)

func ext4FormatAuditArgs(raw json.RawMessage) string {
	var a ext4FormatApplyArgs
	if proto.DecodeArgs(raw, &a) != nil {
		return "invalid args"
	}
	kind, _, err := canonicalExt4Identity(a.IdentityKind, a.IdentityValue, a.ByID)
	if err != nil {
		return "invalid args"
	}
	fs, err := formatFilesystem(a.Filesystem)
	if err != nil {
		return "invalid args"
	}
	return "kind=" + string(kind) + " fs=" + fs
}

// canonicalExt4Identity validates the persist identity with the shared
// storagecap rules (HC-016) and returns its canonical spelling, the same one
// the storage inventory uses, so every spelling of one disk is one journal
// target, lock and state digest. byID only says whether a bare WWN value is
// the EUI an nvme-eui path names; ext4IdentityAgrees checks the path itself.
func canonicalExt4Identity(kind, value, byID string) (storagecap.IdentityKind, string, error) {
	k := storagecap.IdentityKind(kind)
	if !k.Strongest() {
		return "", "", &proto.Error{Code: proto.CodeBadRequest, Message: "persist identity must be wwn, nvme-uuid, or serial"}
	}
	if k == storagecap.IdentitySerial && !ext4SerialRE.MatchString(value) {
		return "", "", &proto.Error{Code: proto.CodeBadRequest, Message: "serial identity is not an acceptable disk serial"}
	}
	canonical, ok := storagecap.CanonicalIdentity(k, value, strings.HasPrefix(ext4ByIDBase(byID), "nvme-eui."))
	if !ok {
		msg := "wwn identity is not a world-wide name (a non-zero NAA type 2, 5 or 6, or EUI designator)"
		if k == storagecap.IdentityNVMeUUID {
			msg = "nvme-uuid identity is not a non-zero UUID"
		}
		return "", "", &proto.Error{Code: proto.CodeBadRequest, Message: msg}
	}
	return k, canonical, nil
}

func ext4FormatRequest(a ext4FormatArgs) (storagecap.IdentityKind, string, error) {
	if !storageapply.ValidByID(a.ByID) {
		return "", "", &proto.Error{Code: proto.CodeBadRequest, Message: "by_id must be one /dev/disk/by-id path of a disk or partition"}
	}
	kind, value, err := canonicalExt4Identity(a.IdentityKind, a.IdentityValue, a.ByID)
	if err != nil {
		return "", "", err
	}
	if err := ext4IdentityAgrees(kind, value, a.ByID); err != nil {
		return "", "", err
	}
	if len(a.Confirm) != 1 || a.Confirm[0] != string(storagecap.ConfirmFormat) {
		return "", "", &proto.Error{Code: proto.CodeBadRequest, Message: "confirm must be exactly [format]"}
	}
	return kind, value, nil
}

// ext4IdentityAgrees requires the by-id basename to name the same disk as the
// persist identity. A virtio path with some other disk's WWN is refused.
func ext4IdentityAgrees(kind storagecap.IdentityKind, value, byID string) error {
	base := ext4ByIDBase(byID)
	var ok bool
	switch {
	case strings.HasPrefix(base, "wwn-0x"):
		// udev's wwn-0x names come from NAA designators (ATA IDENTIFY WWN,
		// SCSI VPD 0x83 NAA). Only a valid NAA identity names such a path,
		// so a locally assigned (type 3) value read as EUI, or an explicit
		// eui. spelling, is refused (HC-016 review).
		ok = kind == storagecap.IdentityWWN && strings.HasPrefix(value, "naa.") &&
			storagecap.WWNHex(value) == strings.ToLower(strings.TrimPrefix(base, "wwn-0x"))
	case strings.HasPrefix(base, "nvme-eui."):
		ok = kind == storagecap.IdentityWWN && value == "eui."+strings.ToLower(strings.TrimPrefix(base, "nvme-eui."))
	case strings.HasPrefix(base, "nvme-uuid."):
		ok = kind == storagecap.IdentityNVMeUUID && value == "uuid."+strings.ToLower(strings.TrimPrefix(base, "nvme-uuid."))
	case strings.HasPrefix(base, "ata-"), strings.HasPrefix(base, "scsi-"), strings.HasPrefix(base, "virtio-"):
		rest := base[strings.IndexByte(base, '-')+1:]
		ok = kind == storagecap.IdentitySerial && ext4SerialInName(rest, value)
	}
	if !ok {
		return &proto.Error{Code: proto.CodeBadRequest, Message: "by_id does not match the persist identity"}
	}
	return nil
}

// ext4ByIDBase is the by-id name without its directory and -partN suffix.
func ext4ByIDBase(byID string) string {
	base := filepath.Base(byID)
	if i := strings.LastIndex(base, "-part"); i > 0 && ext4PartSuffix.MatchString(base[i:]) {
		base = base[:i]
	}
	return base
}

func ext4SerialInName(rest, serial string) bool {
	return rest == serial || strings.HasSuffix(rest, "_"+serial) || strings.HasSuffix(rest, "-"+serial)
}

func ext4IdentityTarget(kind storagecap.IdentityKind, value string) string {
	return string(kind) + ":" + value
}

func ext4Device(a ext4FormatArgs) (storageapply.Request, string, error) {
	kind, value, err := ext4FormatRequest(a)
	if err != nil {
		return storageapply.Request{}, "", err
	}
	req := storageapply.Request{Device: storageapply.Device{ByID: a.ByID, IdentityKind: string(kind), IdentityValue: value}}
	return req, ext4IdentityTarget(kind, value), nil
}

func ext4FormatPlan(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
	var a ext4FormatArgs
	if err := proto.DecodeArgs(raw, &a); err != nil {
		return nil, &proto.Error{Code: proto.CodeBadRequest, Message: "arguments must be filesystem, by_id, identity_kind, identity_value, and confirm"}
	}
	fs, err := formatFilesystem(a.Filesystem)
	if err != nil {
		return nil, err
	}
	req, target, err := ext4Device(a)
	if err != nil {
		return nil, err
	}
	f := formatFilesystems[fs]
	res, tok, b, err := f.write.plan(ctx, env, req, target)
	if err != nil {
		return nil, err
	}
	tool := storageapply.MkfsTool(f.write.kind)
	return Ext4FormatPlan{
		Action: ext4FormatAction, Risk: RiskDestructive, StepUpRequired: true, ConfirmationRequired: true,
		Token: tok, ExpiresAt: b.Expires, IdentityKind: req.Device.IdentityKind, Rdev: res.Facts.Rdev, Filesystem: fs,
		Effect:       "Format this disk as " + f.label + ". Existing contents are destroyed.",
		Consequences: []string{"There is no undo.", "The disk is checked again immediately before " + tool + " runs.", "A format that is killed is not retried."},
		Warnings:     []string{"ext4.read does not authorize this.", "The format runs in the storage write helper (homelab-control-storage-apply.socket)."},
	}, nil
}

func ext4FormatApply(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
	var a ext4FormatApplyArgs
	if err := proto.DecodeArgs(raw, &a); err != nil {
		return nil, &proto.Error{Code: proto.CodeBadRequest, Message: "arguments must be the reviewed fields plus token"}
	}
	fs, err := formatFilesystem(a.Filesystem)
	if err != nil {
		return nil, err
	}
	req, target, err := ext4Device(ext4FormatArgs{ByID: a.ByID, IdentityKind: a.IdentityKind, IdentityValue: a.IdentityValue, Confirm: a.Confirm})
	if err != nil {
		return nil, err
	}
	o, err := formatFilesystems[fs].write.apply(ctx, env, req, target, a.Token)
	if err != nil {
		return nil, err
	}
	return Ext4FormatOutcome{OperationID: o.OperationID, Action: ext4FormatAction, Outcome: o.Outcome, Message: o.Message,
		Recovery: o.Recovery, StartedAt: o.StartedAt, FinishedAt: o.FinishedAt}, nil
}
