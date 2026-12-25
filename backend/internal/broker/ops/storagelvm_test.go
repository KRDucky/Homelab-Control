// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package ops

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"homelab-control/backend/internal/broker/proto"
	. "homelab-control/backend/internal/broker/types"
	"homelab-control/backend/internal/storageapply"
)

func lvmTestDisk(i int) lvmDiskArgs {
	return lvmDiskArgs{ByID: fmt.Sprintf("/dev/disk/by-id/wwn-0x5000c5000000%04x", i), IdentityKind: "wwn", IdentityValue: fmt.Sprintf("naa.5000c5000000%04x", i)}
}

func lvmRaw(a lvmCreateArgs) json.RawMessage {
	b, _ := json.Marshal(a)
	return b
}

func raid6Args() lvmCreateArgs {
	a := lvmCreateArgs{VG: "tank2", LV: "media", Profile: "raid6", Confirm: []string{"format"}}
	for i := 1; i <= 5; i++ {
		a.Disks = append(a.Disks, lvmTestDisk(i))
	}
	return a
}

// lvmHelper stands in for hc-storage-apply at the socket.
func lvmHelper(e *applyEnv, got *[]storageapply.Request) {
	e.env.StorageApply = func(_ context.Context, req storageapply.Request) (storageapply.Result, error) {
		e.calls++
		*got = append(*got, req)
		r := storageapply.Result{Version: storageapply.ProtocolVersion, Digest: "d1",
			Facts: storageapply.Facts{LVM: &storageapply.LVMFacts{Extents: 1530, UsableBytes: 1530 << 22, CachePE: 127}}}
		if req.Mode == storageapply.ModeApply {
			r.Outcome, r.Message = storageapply.OutcomeSucceeded, "created"
		}
		return r, nil
	}
}

func TestLVMCreateThroughTheBroker(t *testing.T) {
	e := newApplyEnv(t)
	var reqs []storageapply.Request
	lvmHelper(e, &reqs)
	a := raid6Args()
	c := lvmTestDisk(6)
	a.Cache = &c
	got, err := lvmCreatePlan(context.Background(), e.env, lvmRaw(a))
	if err != nil {
		t.Fatal(err)
	}
	p := got.(LVMCreatePlan)
	if p.Risk != RiskDestructive || !p.StepUpRequired || p.UsableBytes != 1530<<22 || p.CacheBytes != 127<<22 || p.Disks != 5 || p.Profile != "raid6" {
		t.Fatalf("plan %+v", p)
	}
	r := reqs[0]
	if r.Kind != storageapply.KindLVMRAIDCreate || r.LVM == nil || len(r.LVM.Disks) != 5 || r.LVM.Cache == nil || r.LVM.Writeback ||
		r.LVM.Disks[4].IdentityValue != "naa.5000c50000000005" || r.Device != (storageapply.Device{}) {
		t.Fatalf("helper request %+v", r)
	}
	a.Token = p.Token
	got, err = lvmCreateApply(context.Background(), e.env, lvmRaw(a))
	if err != nil {
		t.Fatal(err)
	}
	if out := got.(StorageMountOutcome); out.Outcome != OutcomeSucceeded || out.Action != "create" {
		t.Fatalf("apply %+v", out)
	}
	if _, err := lvmCreateApply(context.Background(), e.env, lvmRaw(a)); errCodeOf(err) != proto.CodeInvalidToken {
		t.Errorf("token reuse: %v", err)
	}
	// A plan for one group cannot apply another.
	b := raid6Args()
	got, _ = lvmCreatePlan(context.Background(), e.env, lvmRaw(b))
	b.Token, b.VG = got.(LVMCreatePlan).Token, "other"
	if _, err := lvmCreateApply(context.Background(), e.env, lvmRaw(b)); errCodeOf(err) != proto.CodeInvalidToken {
		t.Errorf("token for another group: %v", err)
	}
}

func TestLVMCreateNeedsStepUp(t *testing.T) {
	e := newApplyEnv(t)
	var reqs []storageapply.Request
	lvmHelper(e, &reqs)
	a := raid6Args()
	got, err := lvmCreatePlan(context.Background(), e.env, lvmRaw(a))
	if err != nil {
		t.Fatal(err)
	}
	e.env.Actor.StepUpAt = 0
	a.Token = got.(LVMCreatePlan).Token
	if _, err := lvmCreateApply(context.Background(), e.env, lvmRaw(a)); errCodeOf(err) != proto.CodeStepUpRequired {
		t.Fatalf("no step-up: %v", err)
	}
	for _, r := range reqs {
		if r.Mode == storageapply.ModeApply {
			t.Fatal("applied without step-up")
		}
	}
}

func TestLVMCreateArgsAreChecked(t *testing.T) {
	e := newApplyEnv(t)
	var reqs []storageapply.Request
	lvmHelper(e, &reqs)
	edit := func(f func(*lvmCreateArgs)) json.RawMessage {
		a := raid6Args()
		f(&a)
		return lvmRaw(a)
	}
	for name, raw := range map[string]json.RawMessage{
		"bad vg":                  edit(func(a *lvmCreateArgs) { a.VG = "Tank;rm" }),
		"reserved lv":             edit(func(a *lvmCreateArgs) { a.LV = "x_rmeta" }),
		"raid0":                   edit(func(a *lvmCreateArgs) { a.Profile = "raid0" }),
		"no confirm":              edit(func(a *lvmCreateArgs) { a.Confirm = nil }),
		"mount confirm":           edit(func(a *lvmCreateArgs) { a.Confirm = []string{"mount"} }),
		"writeback without cache": edit(func(a *lvmCreateArgs) { a.Writeback, a.Confirm = true, []string{"format", "lvm-writeback"} }),
		"writeback, format only":  edit(func(a *lvmCreateArgs) { c := lvmTestDisk(6); a.Cache, a.Writeback = &c, true }),
		"weak identity":           edit(func(a *lvmCreateArgs) { a.Disks[2].IdentityKind = "path" }),
		"partition":               edit(func(a *lvmCreateArgs) { a.Disks[0].ByID += "-part1" }),
		"kernel name":             edit(func(a *lvmCreateArgs) { a.Disks[0].ByID = "/dev/sda" }),
		"token on plan":           edit(func(a *lvmCreateArgs) { a.Token = "x" }),
		"too many disks":          edit(func(a *lvmCreateArgs) { a.Disks = slices.Repeat(a.Disks[:1], 17) }),
		"unknown field":           json.RawMessage(strings.Replace(string(lvmRaw(raid6Args())), `"vg"`, `"force":true,"vg"`, 1)),
	} {
		if _, err := lvmCreatePlan(context.Background(), e.env, raw); errCodeOf(err) != proto.CodeBadRequest {
			t.Errorf("%s: %v", name, err)
		}
	}
	if e.calls != 0 {
		t.Errorf("the helper was asked %d times", e.calls)
	}
	a := raid6Args()
	c := lvmTestDisk(6)
	a.Cache, a.Writeback, a.Confirm = &c, true, []string{"format", "lvm-writeback"}
	got, err := lvmCreatePlan(context.Background(), e.env, lvmRaw(a))
	if err != nil || !reqs[len(reqs)-1].LVM.Writeback || len(got.(LVMCreatePlan).Warnings) != 2 {
		t.Fatalf("writeback plan: %v %+v", err, got)
	}
	if s := lvmCreateAuditArgs(lvmRaw(a)); s != "vg=tank2 lv=media profile=raid6 disks=5 cache=1 writeback" {
		t.Errorf("audit %q", s)
	}
	if s := lvmCreateAuditArgs(edit(func(a *lvmCreateArgs) { a.VG = "x y" })); s != "invalid args" {
		t.Errorf("audit of bad args %q", s)
	}
}
