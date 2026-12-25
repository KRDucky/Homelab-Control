// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package ops

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"homelab-control/backend/internal/broker/proto"
	. "homelab-control/backend/internal/broker/types"
	"homelab-control/backend/internal/partplan"
	"homelab-control/backend/internal/storageapply"
	"homelab-control/backend/internal/storagecap"
)

// storage.partition.plan / storage.partition.apply write one GPT label from a
// reviewed layout, run by hc-storage-apply (ADR 0019, kind partition.gpt):
// sfdisk --wipe=always --wipe-partitions=always -- <whole-disk by-id>, with
// the generated script on stdin. The script is not caller argv. The broker
// checks the identity, that the by-id name agrees with it, confirm is exactly
// [partition], and that the layout is a valid GPT layout. The helper checks,
// on review, immediately before sfdisk and after it: a block device,
// unmounted, without holders, sfdisk in a trusted location, the same device
// number, logical block size and size; after exit 0 it reads the table back
// with sfdisk --json and it must equal the plan, or the outcome is uncertain.
// A killed, timed-out, or non-zero sfdisk is uncertain and is not retried.
// Nothing here formats a filesystem.

const partApplyOpName = "storage.partition"

const partApplyAction = "partition"

var partWrite = storageWrite{
	op: partApplyOpName, action: partApplyAction, kind: storageapply.KindPartitionGPT, verb: "partitioned",
	recovery: []string{"Do not retry blindly. The partition table may be partial. Inspect the disk, then review a new plan.",
		"On the host, do not run sfdisk again until the device identity and mounts have been checked."},
	budget: storageapply.PartitionTimeout + storageapply.PinBudget() + 2*time.Minute,
}

type partApplyArgs struct {
	ByID          string           `json:"by_id"`
	IdentityKind  string           `json:"identity_kind"`
	IdentityValue string           `json:"identity_value"`
	Confirm       []string         `json:"confirm"`
	DiskBytes     uint64           `json:"disk_bytes"`
	Parts         []partplan.Slice `json:"parts"`
}

type partApplyApplyArgs struct {
	ByID          string           `json:"by_id"`
	IdentityKind  string           `json:"identity_kind"`
	IdentityValue string           `json:"identity_value"`
	Confirm       []string         `json:"confirm"`
	DiskBytes     uint64           `json:"disk_bytes"`
	Parts         []partplan.Slice `json:"parts"`
	Token         string           `json:"token"`
}

func partApplyAuditArgs(raw json.RawMessage) string {
	var a partApplyApplyArgs
	if proto.DecodeArgs(raw, &a) != nil {
		return "invalid args"
	}
	kind, _, err := canonicalExt4Identity(a.IdentityKind, a.IdentityValue, a.ByID)
	if err != nil {
		return "invalid args"
	}
	return fmt.Sprintf("kind=%s slices=%d", kind, len(a.Parts))
}

func partApplyRequest(a partApplyArgs) (storagecap.IdentityKind, string, string, error) {
	if !storageapply.ValidWholeDiskByID(a.ByID) {
		return "", "", "", &proto.Error{Code: proto.CodeBadRequest, Message: "by_id must be one whole-disk /dev/disk/by-id path"}
	}
	kind, value, err := canonicalExt4Identity(a.IdentityKind, a.IdentityValue, a.ByID)
	if err != nil {
		return "", "", "", err
	}
	if err := ext4IdentityAgrees(kind, value, a.ByID); err != nil {
		return "", "", "", err
	}
	if len(a.Confirm) != 1 || a.Confirm[0] != string(storagecap.ConfirmPartition) {
		return "", "", "", &proto.Error{Code: proto.CodeBadRequest, Message: "confirm must be exactly [partition]"}
	}
	script, err := partplan.GPTScript(partplan.Request{DiskBytes: a.DiskBytes, Parts: a.Parts}, 512)
	if err != nil {
		// 512 is only a shape check here. The observed size is checked later.
		script, err = partplan.GPTScript(partplan.Request{DiskBytes: a.DiskBytes, Parts: a.Parts}, 4096)
	}
	if err != nil {
		return "", "", "", &proto.Error{Code: proto.CodeBadRequest, Message: err.Error()}
	}
	return kind, value, script, nil
}

func partDevice(a partApplyArgs) (storageapply.Request, string, error) {
	kind, value, _, err := partApplyRequest(a)
	if err != nil {
		return storageapply.Request{}, "", err
	}
	req := storageapply.Request{
		Device:    storageapply.Device{ByID: a.ByID, IdentityKind: string(kind), IdentityValue: value},
		Partition: &storageapply.Partition{DiskBytes: a.DiskBytes, Parts: a.Parts},
	}
	return req, ext4IdentityTarget(kind, value), nil
}

func partApplyPlan(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
	var a partApplyArgs
	if err := proto.DecodeArgs(raw, &a); err != nil {
		return nil, &proto.Error{Code: proto.CodeBadRequest, Message: "arguments must be by_id, identity, confirm, disk_bytes, and parts"}
	}
	req, target, err := partDevice(a)
	if err != nil {
		return nil, err
	}
	res, tok, b, err := partWrite.plan(ctx, env, req, target)
	if err != nil {
		return nil, err
	}
	return PartitionWritePlan{
		Action: partApplyAction, Risk: RiskDestructive, StepUpRequired: true, ConfirmationRequired: true,
		Token: tok, ExpiresAt: b.Expires, IdentityKind: req.Device.IdentityKind, Rdev: res.Facts.Rdev, SliceCount: len(a.Parts),
		Effect:       "Replace the partition table on this disk with the reviewed GPT layout. Existing contents are destroyed. Filesystems are not formatted.",
		Consequences: []string{"There is no undo.", "The disk is checked again immediately before sfdisk runs.", "A partition write that is killed is not retried."},
		Warnings: []string{"storage.read does not authorize this.", "ext4.format does not authorize this.",
			"The write runs in the storage write helper (homelab-control-storage-apply.socket)."},
	}, nil
}

func partApplyApply(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
	var a partApplyApplyArgs
	if err := proto.DecodeArgs(raw, &a); err != nil {
		return nil, &proto.Error{Code: proto.CodeBadRequest, Message: "arguments must be the reviewed fields plus token"}
	}
	req, target, err := partDevice(partApplyArgs{ByID: a.ByID, IdentityKind: a.IdentityKind, IdentityValue: a.IdentityValue,
		Confirm: a.Confirm, DiskBytes: a.DiskBytes, Parts: a.Parts})
	if err != nil {
		return nil, err
	}
	o, err := partWrite.apply(ctx, env, req, target, a.Token)
	if err != nil {
		return nil, err
	}
	return PartitionWriteOutcome{OperationID: o.OperationID, Action: partApplyAction, Outcome: o.Outcome, Message: o.Message,
		Recovery: o.Recovery, StartedAt: o.StartedAt, FinishedAt: o.FinishedAt}, nil
}
