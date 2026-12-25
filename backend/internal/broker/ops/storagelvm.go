// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package ops

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"time"

	"homelab-control/backend/internal/broker/proto"
	. "homelab-control/backend/internal/broker/types"
	"homelab-control/backend/internal/storageapply"
)

// storage.lvm.create.*: PVs on blank whole disks, one tagged volume group, one
// RAID logical volume, optionally one SSD as a cache volume (S3, ADR 0019 kind
// lvm.raid.create; the owner's reference configuration is RAID6 + SSD cache).
// Destructive: every disk is erased. The broker checks each by-id name against
// its persist identity and the confirmation words; hc-storage-apply checks the
// disks, computes the size, runs the commands and reads the result back.

const lvmCreateOpName = "storage.lvm.create"

var lvmCreateWrite = storageWrite{
	op: lvmCreateOpName, action: "create", kind: storageapply.KindLVMRAIDCreate, verb: "created",
	recovery: []string{"Do not retry blindly. Some disks may already be LVM physical volumes. Check with pvs, vgs and lvs before reviewing again.",
		"A volume group Homelab Control created carries the tag homelab-control."},
	budget: storageapply.LVMBudget() + time.Minute,
}

type lvmDiskArgs struct {
	ByID          string `json:"by_id"`
	IdentityKind  string `json:"identity_kind"`
	IdentityValue string `json:"identity_value"`
}

type lvmCreateArgs struct {
	VG        string        `json:"vg"`
	LV        string        `json:"lv"`
	Profile   string        `json:"profile"`
	Disks     []lvmDiskArgs `json:"disks"`
	Cache     *lvmDiskArgs  `json:"cache,omitempty"`
	Writeback bool          `json:"writeback"`
	Confirm   []string      `json:"confirm"`
	Token     string        `json:"token,omitempty"`
}

func lvmCreateAuditArgs(raw json.RawMessage) string {
	var a lvmCreateArgs
	if proto.DecodeArgs(raw, &a) != nil || !storageapply.ValidLVMName(a.VG) || !storageapply.ValidLVMName(a.LV) {
		return "invalid args"
	}
	if _, ok := storageapply.LVMProfiles[a.Profile]; !ok || len(a.Disks) > storageapply.MaxLVMDisks {
		return "invalid args"
	}
	s := "vg=" + a.VG + " lv=" + a.LV + " profile=" + a.Profile + " disks=" + strconv.Itoa(len(a.Disks))
	if a.Cache != nil {
		s += " cache=1"
		if a.Writeback {
			s += " writeback"
		}
	}
	return s
}

func lvmDevice(d lvmDiskArgs) (storageapply.Device, error) {
	if !storageapply.ValidWholeDiskByID(d.ByID) {
		return storageapply.Device{}, &proto.Error{Code: proto.CodeBadRequest, Message: "each disk must be a whole-disk /dev/disk/by-id path"}
	}
	req, _, err := ext4Device(ext4FormatArgs{ByID: d.ByID, IdentityKind: d.IdentityKind, IdentityValue: d.IdentityValue, Confirm: []string{"format"}})
	return req.Device, err
}

func lvmCreateRequest(a lvmCreateArgs) (storageapply.Request, string, error) {
	bad := func(msg string) (storageapply.Request, string, error) {
		return storageapply.Request{}, "", &proto.Error{Code: proto.CodeBadRequest, Message: msg}
	}
	if !storageapply.ValidLVMName(a.VG) || !storageapply.ValidLVMName(a.LV) {
		return bad("vg and lv must be 1 to 31 lowercase letters, digits and _, starting with a letter")
	}
	if _, ok := storageapply.LVMProfiles[a.Profile]; !ok {
		return bad("profile must be raid1, raid5, raid6 or raid10")
	}
	if len(a.Disks) == 0 || len(a.Disks) > storageapply.MaxLVMDisks {
		return bad("name 1 to " + strconv.Itoa(storageapply.MaxLVMDisks) + " disks")
	}
	want := []string{"format"}
	if a.Writeback {
		if a.Cache == nil {
			return bad("writeback is a cache mode; no cache disk was named")
		}
		want = append(want, "lvm-writeback")
	}
	if !slices.Equal(a.Confirm, want) {
		if a.Writeback {
			return bad(`confirm must be exactly ["format","lvm-writeback"]: every disk is erased, and a writeback cache loses data if the SSD fails`)
		}
		return bad(`confirm must be exactly ["format"]: every disk is erased`)
	}
	l := &storageapply.LVM{VG: a.VG, LV: a.LV, Profile: a.Profile, Writeback: a.Writeback}
	for _, d := range a.Disks {
		dev, err := lvmDevice(d)
		if err != nil {
			return storageapply.Request{}, "", err
		}
		l.Disks = append(l.Disks, dev)
	}
	if a.Cache != nil {
		dev, err := lvmDevice(*a.Cache)
		if err != nil {
			return storageapply.Request{}, "", err
		}
		l.Cache = &dev
	}
	return storageapply.Request{LVM: l}, "lvm:" + a.VG, nil
}

func lvmCreatePlan(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
	var a lvmCreateArgs
	if err := proto.DecodeArgs(raw, &a); err != nil || a.Token != "" {
		return nil, &proto.Error{Code: proto.CodeBadRequest, Message: "arguments must be vg, lv, profile, disks, cache, writeback and confirm"}
	}
	req, target, err := lvmCreateRequest(a)
	if err != nil {
		return nil, err
	}
	res, tok, b, err := lvmCreateWrite.plan(ctx, env, req, target)
	if err != nil {
		return nil, err
	}
	f := res.Facts.LVM
	if f == nil {
		return nil, &proto.Error{Code: proto.CodeInternal, Message: "the storage write helper did not report the size"}
	}
	p := LVMCreatePlan{Action: "create", Risk: RiskDestructive, StepUpRequired: true, ConfirmationRequired: true,
		Token: tok, ExpiresAt: b.Expires, VG: a.VG, LV: a.LV, Profile: a.Profile, Disks: len(a.Disks),
		UsableBytes: f.UsableBytes, Extents: f.Extents, CacheBytes: f.CachePE * storageapply.LVMExtent,
		Effect: "Erase " + strconv.Itoa(len(a.Disks)) + " disks and create volume group " + a.VG + " with one " + a.Profile + " logical volume " + a.LV + ".",
		Consequences: []string{"Everything on every listed disk is erased.",
			"The volume has no filesystem yet; format and mount it next.",
			"The initial RAID sync runs in the background after creation; redundancy is complete when it finishes."},
		Warnings: []string{"The change runs in the storage write helper (homelab-control-storage-apply.socket)."}}
	if a.Cache != nil {
		p.Consequences = append(p.Consequences, "The SSD is erased and attached as a cache.")
		if a.Writeback {
			p.Warnings = append(p.Warnings, "Writeback cache: data not yet written to the RAID is lost if the SSD fails.")
		}
	}
	return p, nil
}

func lvmCreateApply(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
	var a lvmCreateArgs
	if err := proto.DecodeArgs(raw, &a); err != nil {
		return nil, &proto.Error{Code: proto.CodeBadRequest, Message: "arguments must be the reviewed fields plus token"}
	}
	req, target, err := lvmCreateRequest(a)
	if err != nil {
		return nil, err
	}
	o, err := lvmCreateWrite.apply(ctx, env, req, target, a.Token)
	if err != nil {
		return nil, err
	}
	return StorageMountOutcome{OperationID: o.OperationID, Action: "create", Outcome: o.Outcome, Message: o.Message,
		Recovery: o.Recovery, StartedAt: o.StartedAt, FinishedAt: o.FinishedAt}, nil
}
