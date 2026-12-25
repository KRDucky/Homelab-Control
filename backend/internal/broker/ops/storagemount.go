// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package ops

import (
	"context"
	"encoding/json"
	"time"

	"homelab-control/backend/internal/broker/proto"
	. "homelab-control/backend/internal/broker/types"
	"homelab-control/backend/internal/storageapply"
)

// storage.mount.* and storage.unmount.*: a persistent ext4 mount under /mnt
// or /srv, and its removal, run by hc-storage-apply (ADR 0019, kinds
// fs.mount.ext4 and fs.unmount). The broker checks the identity, the mount
// point grammar and the confirmation word; the helper checks the disk, the
// filesystem, the mount point and /etc/fstab on review, again immediately
// before the change, and reads the mount back. Risk is disruptive: no data is
// destroyed, but a password re-entry is required.

const (
	mountOpName   = "storage.mount"
	unmountOpName = "storage.unmount"
)

var (
	mountWrite = storageWrite{
		op: mountOpName, action: "mount", kind: storageapply.KindMountExt4, verb: "mounted", risk: RiskDisruptive,
		recovery: []string{"Check /etc/fstab for a line ending in x-homelab-control and the mount point with findmnt before trying again.",
			"The table before the change is in " + storageapply.FstabBackup + "."},
		budget: 4*storageapply.SystemctlTimeout + time.Minute,
	}
	unmountWrite = storageWrite{
		op: unmountOpName, action: "unmount", kind: storageapply.KindUnmount, verb: "unmounted", risk: RiskDisruptive,
		recovery: []string{"Check with findmnt whether the path is still mounted and whether /etc/fstab still lists it before trying again.",
			"The table before the change is in " + storageapply.FstabBackup + "."},
		budget: 3*storageapply.SystemctlTimeout + time.Minute,
	}
)

type mountArgs struct {
	ByID          string   `json:"by_id"`
	IdentityKind  string   `json:"identity_kind"`
	IdentityValue string   `json:"identity_value"`
	Path          string   `json:"path"`
	ReadOnly      bool     `json:"read_only"`
	Confirm       []string `json:"confirm"`
	Token         string   `json:"token,omitempty"`
}

type unmountArgs struct {
	Path    string   `json:"path"`
	Confirm []string `json:"confirm"`
	Token   string   `json:"token,omitempty"`
}

func mountAuditArgs(raw json.RawMessage) string {
	var a mountArgs
	if proto.DecodeArgs(raw, &a) != nil || !storageapply.ValidMountPath(a.Path) {
		return "invalid args"
	}
	return "path=" + a.Path
}

func unmountAuditArgs(raw json.RawMessage) string {
	var a unmountArgs
	if proto.DecodeArgs(raw, &a) != nil || !storageapply.ValidMountPath(a.Path) {
		return "invalid args"
	}
	return "path=" + a.Path
}

func mountRequest(a mountArgs) (storageapply.Request, string, error) {
	if !storageapply.ValidMountPath(a.Path) {
		return storageapply.Request{}, "", &proto.Error{Code: proto.CodeBadRequest, Message: "path must be one to three plain names under /mnt or /srv"}
	}
	if len(a.Confirm) != 1 || a.Confirm[0] != "mount" {
		return storageapply.Request{}, "", &proto.Error{Code: proto.CodeBadRequest, Message: "confirm must be exactly [mount]"}
	}
	req, target, err := ext4Device(ext4FormatArgs{ByID: a.ByID, IdentityKind: a.IdentityKind, IdentityValue: a.IdentityValue, Confirm: []string{"format"}})
	if err != nil {
		return storageapply.Request{}, "", err
	}
	req.Mount = &storageapply.Mount{Path: a.Path, ReadOnly: a.ReadOnly}
	return req, target, nil
}

func unmountRequest(a unmountArgs) (storageapply.Request, string, error) {
	if !storageapply.ValidMountPath(a.Path) {
		return storageapply.Request{}, "", &proto.Error{Code: proto.CodeBadRequest, Message: "path must be one to three plain names under /mnt or /srv"}
	}
	if len(a.Confirm) != 1 || a.Confirm[0] != "unmount" {
		return storageapply.Request{}, "", &proto.Error{Code: proto.CodeBadRequest, Message: "confirm must be exactly [unmount]"}
	}
	return storageapply.Request{Mount: &storageapply.Mount{Path: a.Path}}, "mount:" + a.Path, nil
}

func mountPlanResult(action string, res storageapply.Result, tok string, exp time.Time, effect string, consequences []string) StorageMountPlan {
	return StorageMountPlan{Action: action, Risk: RiskDisruptive, StepUpRequired: true, ConfirmationRequired: true,
		Token: tok, ExpiresAt: exp, MountUnit: res.Facts.MountUnit, FstabLine: res.Facts.FstabLine, FSType: res.Facts.FSType, FSUUID: res.Facts.FSUUID,
		Effect: effect, Consequences: consequences,
		Warnings: []string{"The change runs in the storage write helper (homelab-control-storage-apply.socket)."}}
}

// mountText describes a mount of the filesystem the helper detected (ext4,
// xfs or btrfs), read-only or read-write.
func mountText(fsType, path string, readOnly bool) (string, []string) {
	name := map[string]string{"ext4": "ext4", "xfs": "XFS", "btrfs": "Btrfs"}[fsType]
	if name == "" {
		name = "the"
	}
	access, writes := "read-write", "Programs can then create, change and delete files on it."
	if readOnly {
		access, writes = "read-only", "Files on it cannot be changed through this mount."
	}
	replay := map[string]string{
		"ext4":  "ext4 replays its journal",
		"xfs":   "XFS replays its log",
		"btrfs": "Btrfs replays its log tree",
	}[fsType]
	if replay == "" {
		replay = "the filesystem may replay its journal"
	}
	return "Mount this " + name + " filesystem " + access + " at " + path + " now and at every boot.",
		[]string{"One line is added to /etc/fstab; the old table is kept in " + storageapply.FstabBackup + ".",
			"A missing disk does not stop the boot (nofail).",
			writes,
			"The disk is not formatted or partitioned. Mounting can still write to it: " + replay + " if it was not cleanly unmounted, even for a read-only mount."}
}

func storageMountPlan(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
	var a mountArgs
	if err := proto.DecodeArgs(raw, &a); err != nil || a.Token != "" {
		return nil, &proto.Error{Code: proto.CodeBadRequest, Message: "arguments must be by_id, identity_kind, identity_value, path, read_only and confirm"}
	}
	req, target, err := mountRequest(a)
	if err != nil {
		return nil, err
	}
	res, tok, b, err := mountWrite.plan(ctx, env, req, target)
	if err != nil {
		return nil, err
	}
	effect, consequences := mountText(res.Facts.FSType, a.Path, a.ReadOnly)
	p := mountPlanResult("mount", res, tok, b.Expires, effect, consequences)
	p.Path = a.Path
	return p, nil
}

func storageMountApply(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
	var a mountArgs
	if err := proto.DecodeArgs(raw, &a); err != nil {
		return nil, &proto.Error{Code: proto.CodeBadRequest, Message: "arguments must be the reviewed fields plus token"}
	}
	req, target, err := mountRequest(a)
	if err != nil {
		return nil, err
	}
	o, err := mountWrite.apply(ctx, env, req, target, a.Token)
	if err != nil {
		return nil, err
	}
	return StorageMountOutcome{OperationID: o.OperationID, Action: "mount", Outcome: o.Outcome, Message: o.Message,
		Recovery: o.Recovery, StartedAt: o.StartedAt, FinishedAt: o.FinishedAt}, nil
}

func storageUnmountPlan(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
	var a unmountArgs
	if err := proto.DecodeArgs(raw, &a); err != nil || a.Token != "" {
		return nil, &proto.Error{Code: proto.CodeBadRequest, Message: "arguments must be path and confirm"}
	}
	req, target, err := unmountRequest(a)
	if err != nil {
		return nil, err
	}
	res, tok, b, err := unmountWrite.plan(ctx, env, req, target)
	if err != nil {
		return nil, err
	}
	p := mountPlanResult("unmount", res, tok, b.Expires, "Unmount "+a.Path+" and remove its line from /etc/fstab.",
		[]string{"Programs using files under " + a.Path + " make the unmount fail; then nothing is changed.",
			"The directory and the data on the disk are kept."})
	p.Path = a.Path
	return p, nil
}

func storageUnmountApply(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
	var a unmountArgs
	if err := proto.DecodeArgs(raw, &a); err != nil {
		return nil, &proto.Error{Code: proto.CodeBadRequest, Message: "arguments must be the reviewed fields plus token"}
	}
	req, target, err := unmountRequest(a)
	if err != nil {
		return nil, err
	}
	o, err := unmountWrite.apply(ctx, env, req, target, a.Token)
	if err != nil {
		return nil, err
	}
	return StorageMountOutcome{OperationID: o.OperationID, Action: "unmount", Outcome: o.Outcome, Message: o.Message,
		Recovery: o.Recovery, StartedAt: o.StartedAt, FinishedAt: o.FinishedAt}, nil
}
