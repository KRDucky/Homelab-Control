// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"time"

	"bytes"
	"context"
	"encoding/json"
	"homelab-control/backend/internal/storageprobe"
	"os"
	"strings"
	"testing"

	"homelab-control/backend/internal/replaceexec"
	"homelab-control/backend/internal/replaceplan"
	"homelab-control/backend/internal/storageinfo"
	"homelab-control/backend/internal/storagetools"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("../../internal/storagetools/testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

type world struct {
	ran     [][]string
	exit    int
	blocks  []storagetools.BlockDevice
	newSize uint64
	ev      replaceplan.DeviceEvidence
	read    []string
}

// fakes serve the real OpenZFS 2.4 fixture (pool tank: mirror vdb, vdc), a
// graph with a blank 20 GiB disk virtio-NEW1 (serial NEW1) and record runs.
func (w *world) deps(t *testing.T) deps {
	zfs, err := storagetools.ParseZFS(fixture(t, "zpool-list-2.4.txt"), fixture(t, "zpool-status-2.4.txt"), fixture(t, "zfs-list-2.4.txt"))
	if err != nil {
		t.Fatal(err)
	}
	return deps{
		probe: func(_ context.Context, scope string) storagetools.Result {
			if scope == storagetools.ScopeZFS {
				return storagetools.Result{ZFS: &zfs}
			}
			return storagetools.Result{Blocks: w.blocks}
		},
		graph: func(context.Context) (storageinfo.Graph, error) {
			return storageinfo.Graph{Notes: []string{storageinfo.NoteSignaturesNotProbed}, Nodes: []storageinfo.Node{
				{ID: "d:vdb", Kind: storageinfo.KindBlock, Name: "vdb", DeviceNumber: "252:16", SizeBytes: 10 << 30, PersistentID: "serial:OLD",
					Identifiers: []storageinfo.Identifier{{Kind: storageinfo.KindSerial, Value: "OLD"}}},
				{ID: "d:vdx", Kind: storageinfo.KindBlock, Name: "vdx", DeviceNumber: "252:48", SizeBytes: w.newSize, PersistentID: "serial:NEW1",
					Identifiers: []storageinfo.Identifier{{Kind: storageinfo.KindSerial, Value: "NEW1"}, {Kind: "by-id", Value: "virtio-NEW1"}}},
			}}, nil
		},
		run: func(_ context.Context, argv []string) (int, string, error) {
			w.ran = append(w.ran, argv)
			return w.exit, "", nil
		},
		inspect: func(_ context.Context, kname string) replaceplan.DeviceEvidence {
			w.read = append(w.read, kname)
			return w.ev
		},
	}
}

func newWorld() *world {
	return &world{newSize: 20 << 30, blocks: []storagetools.BlockDevice{{KName: "vdb", FSType: "zfs_member", UUID: "1"}, {KName: "vdx"}}}
}

var plan = replaceplan.Request{Technology: "zfs", Target: "tank", Member: "vdb", New: "virtio-NEW1"}

func review(t *testing.T, w *world) replaceexec.Result {
	t.Helper()
	return handle(context.Background(), replaceexec.Request{Version: 1, Mode: replaceexec.ModeReview, Plan: plan}, w.deps(t))
}

func TestReviewReturnsTheCommandsAndRunsNothing(t *testing.T) {
	w := newWorld()
	res := review(t, w)
	if res.Refused != "" || res.Digest == "" || len(res.Commands) != 1 ||
		strings.Join(res.Commands[0], " ") != "zpool replace tank vdb /dev/disk/by-id/virtio-NEW1" || len(w.ran) != 0 {
		t.Fatalf("%+v ran=%q", res, w.ran)
	}
}

func TestApplyRunsTheReviewedCommand(t *testing.T) {
	w := newWorld()
	d := review(t, w).Digest
	res := handle(context.Background(), replaceexec.Request{Version: 1, Mode: replaceexec.ModeApply, Plan: plan, Digest: d, ConfirmSerial: "NEW1"}, w.deps(t))
	if res.Refused != "" || len(res.Steps) != 1 || res.Steps[0].ExitCode != 0 || len(w.ran) != 1 {
		t.Fatalf("%+v ran=%q", res, w.ran)
	}
}

func TestApplyRefusesAndRunsNothing(t *testing.T) {
	cases := map[string]func(w *world, r *replaceexec.Request){
		"changed state": func(w *world, r *replaceexec.Request) { r.Digest = strings.Repeat("0", 64) },
		"wrong serial":  func(w *world, r *replaceexec.Request) { r.ConfirmSerial = "OLD" },
		"no serial":     func(w *world, r *replaceexec.Request) { r.ConfirmSerial = "" },
		"disk now in use": func(w *world, r *replaceexec.Request) {
			w.blocks = append(w.blocks, storagetools.BlockDevice{KName: "vdx", FSType: "ext4", UUID: "9"})
		},
		"signatures unprobed": func(w *world, r *replaceexec.Request) { w.blocks = nil },
		"disk too small":      func(w *world, r *replaceexec.Request) { w.newSize = 1 << 30 },
		"unknown technology":  func(w *world, r *replaceexec.Request) { r.Plan.Technology = "lvm" },
		"bad mode":            func(w *world, r *replaceexec.Request) { r.Mode = "run" },
	}
	for name, change := range cases {
		w := newWorld()
		req := replaceexec.Request{Version: 1, Mode: replaceexec.ModeApply, Plan: plan, Digest: review(t, w).Digest, ConfirmSerial: "NEW1"}
		change(w, &req)
		res := handle(context.Background(), req, w.deps(t))
		if res.Refused == "" || len(w.ran) != 0 || len(res.Steps) != 0 {
			t.Errorf("%s: %+v ran=%q", name, res.Refused, w.ran)
		}
	}
}

func TestAFailingCommandStopsTheRun(t *testing.T) {
	w := newWorld()
	w.exit = 1
	d := review(t, w).Digest
	res := handle(context.Background(), replaceexec.Request{Version: 1, Mode: replaceexec.ModeApply, Plan: plan, Digest: d, ConfirmSerial: "NEW1"}, w.deps(t))
	if len(res.Steps) != 1 || res.Steps[0].ExitCode != 1 {
		t.Fatalf("%+v", res)
	}
}

func TestServeReadsOneClosedRequest(t *testing.T) {
	w := newWorld()
	var out bytes.Buffer
	body, _ := json.Marshal(replaceexec.Request{Version: 1, Mode: replaceexec.ModeReview, Plan: plan})
	if err := serve(bytes.NewReader(body), &out, w.deps(t)); err != nil {
		t.Fatal(err)
	}
	var res replaceexec.Result
	if err := json.Unmarshal(out.Bytes(), &res); err != nil || res.Digest == "" {
		t.Fatalf("%s %v", out.Bytes(), err)
	}
	if err := serve(strings.NewReader(`{"version":1,"mode":"review","argv":["sh"]}`), &out, w.deps(t)); err == nil {
		t.Fatal("unknown field accepted")
	}
	if err := serve(strings.NewReader(strings.Repeat(" ", maxRequestBytes+1)), &out, w.deps(t)); err == nil {
		t.Fatal("oversized request accepted")
	}
}

// lsblk (the udev database) can miss a signature: an md 1.0 or ZFS label at
// the end of the disk, a stale udev cache, or a disk held by device-mapper.
// The helper reads the new disk itself and refuses on any direct evidence,
// even when lsblk says the disk is blank.
func TestTheNewDiskIsReadDirectlyNotOnlyThroughLsblk(t *testing.T) {
	for name, ev := range map[string]replaceplan.DeviceEvidence{
		"signature lsblk missed": {Signatures: []string{"linux_raid_member@0x4fffe000"}},
		"busy":                   {Busy: true},
		"partition":              {Partitions: []string{"vdx1"}},
		"holder":                 {Holders: []string{"dm-0"}},
		"unreadable":             {Err: "open: permission denied"},
	} {
		w := newWorld()
		w.ev = ev
		res := review(t, w)
		if res.Refused == "" || res.Digest != "" || len(w.read) != 1 || w.read[0] != "vdx" {
			t.Fatalf("%s: refused=%q digest=%q read=%v", name, res.Refused, res.Digest, w.read)
		}
		dig := review(t, newWorld()).Digest
		w = newWorld()
		w.ev = ev
		res = handle(context.Background(), replaceexec.Request{Version: 1, Mode: replaceexec.ModeApply, Plan: plan, Digest: dig, ConfirmSerial: "NEW1"}, w.deps(t))
		if res.Refused == "" || len(w.ran) != 0 {
			t.Fatalf("%s: apply ran %v (refused %q)", name, w.ran, res.Refused)
		}
	}
	w := newWorld()
	w.ev = replaceplan.DeviceEvidence{DataAtEnds: true}
	if res := review(t, w); res.Refused != "" || !hasCheck(res.Report, "new-blank-direct", "warn") {
		t.Fatalf("leftover data without a signature is a warning: %q %+v", res.Refused, res.Report.Checks)
	}
	if res := review(t, newWorld()); !hasCheck(res.Report, "new-blank-direct", "pass") {
		t.Fatalf("a blank disk passes the direct check: %+v", res.Report.Checks)
	}
}

func hasCheck(r replaceplan.Report, id, status string) bool {
	for _, c := range r.Checks {
		if c.ID == id && c.Status == status {
			return true
		}
	}
	return false
}

// storageprobe admits one Run per interval in a process, and the helper
// probes twice per request (lsblk, then the technology's report). The second
// call must wait for the interval instead of returning an empty report
// (VM finding 2026-12-01: every review said "no mdadm --detail report").
func TestProbeWaitsOutTheInProcessRateLimit(t *testing.T) {
	var last time.Time
	calls := 0
	runProbe := func(_ context.Context, req storagetools.Request) storagetools.Result {
		calls++
		if !last.IsZero() && time.Since(last) < 50*time.Millisecond {
			return storagetools.Result{Errors: []string{storageprobe.RateLimited}, Partial: true}
		}
		last = time.Now()
		return storagetools.Result{Md: &storagetools.MdReport{}}
	}
	ctx := context.Background()
	if r := probeWith(ctx, "", runProbe, 50*time.Millisecond); r.Md == nil {
		t.Fatal("first probe")
	}
	if r := probeWith(ctx, storagetools.ScopeMd, runProbe, 50*time.Millisecond); r.Md == nil || calls != 3 {
		t.Fatalf("second probe was not retried after the interval: %+v calls=%d", r, calls)
	}
}

// HC-016 (owner 2026-12-21: for NVMe "use whatever identifier works"): an
// NVMe namespace has no serial of its own. Its controller serial confirms
// the replacement when no other disk shares it; when another namespace of
// the same controller does, review refuses before a token is issued.
func nvmeWorld(t *testing.T, w *world, shared bool) deps {
	return nvmeWorldWith(t, w, func() bool { return shared }, storageinfo.KindControllerSerial)
}

// nvmeWorldWith adds a second whole disk whose label serial is also CTRL1
// (as a controller serial or its own serial, by kind) when sibling()
// reports true at the time the graph is read.
func nvmeWorldWith(t *testing.T, w *world, sibling func() bool, kind string) deps {
	d := w.deps(t)
	graph := d.graph
	d.graph = func(ctx context.Context) (storageinfo.Graph, error) {
		g, err := graph(ctx)
		for i := range g.Nodes {
			if g.Nodes[i].Name == "vdx" {
				g.Nodes[i].PersistentID = "nvme-uuid:uuid.12345678-1234-1234-1234-123456789abc"
				g.Nodes[i].Identifiers = []storageinfo.Identifier{{Kind: storageinfo.KindControllerSerial, Value: "CTRL1"}, {Kind: "by-id", Value: "virtio-NEW1"}}
			}
		}
		if sibling() {
			g.Nodes = append(g.Nodes, storageinfo.Node{ID: "d:vdy", Kind: storageinfo.KindBlock, Name: "vdy", DeviceNumber: "252:64",
				PersistentID: "nvme-uuid:uuid.22345678-1234-1234-1234-123456789abc",
				Identifiers:  []storageinfo.Identifier{{Kind: kind, Value: "CTRL1"}}})
		}
		return g, err
	}
	return d
}

func TestAUniqueControllerSerialConfirmsAnNVMeReplacement(t *testing.T) {
	w := newWorld()
	d := nvmeWorld(t, w, false)
	rev := handle(context.Background(), replaceexec.Request{Version: 1, Mode: replaceexec.ModeReview, Plan: plan}, d)
	if rev.Refused != "" || rev.Digest == "" || rev.Report.New.ConfirmWith != "CTRL1" {
		t.Fatalf("%+v", rev)
	}
	bad := handle(context.Background(), replaceexec.Request{Version: 1, Mode: replaceexec.ModeApply, Plan: plan, Digest: rev.Digest, ConfirmSerial: "NEW1"}, d)
	if bad.Refused == "" || len(w.ran) != 0 {
		t.Fatalf("wrong serial accepted: %+v", bad)
	}
	res := handle(context.Background(), replaceexec.Request{Version: 1, Mode: replaceexec.ModeApply, Plan: plan, Digest: rev.Digest, ConfirmSerial: "CTRL1"}, d)
	if res.Refused != "" || len(w.ran) != 1 {
		t.Fatalf("%+v ran=%q", res, w.ran)
	}
}

func TestReviewRefusesASharedControllerSerial(t *testing.T) {
	w := newWorld()
	res := handle(context.Background(), replaceexec.Request{Version: 1, Mode: replaceexec.ModeReview, Plan: plan}, nvmeWorld(t, w, true))
	if !strings.Contains(res.Refused, "no label serial that tells it apart") || res.Digest != "" || len(w.ran) != 0 {
		t.Fatalf("%+v", res)
	}
}

// Review finding m4: a sibling namespace that appears between review and
// apply makes the controller serial ambiguous, so apply refuses; and a
// controller serial equal to another disk's own serial never confirms.
func TestApplyRefusesWhenASiblingAppearsAfterReview(t *testing.T) {
	w := newWorld()
	appeared := false
	d := nvmeWorldWith(t, w, func() bool { return appeared }, storageinfo.KindControllerSerial)
	rev := handle(context.Background(), replaceexec.Request{Version: 1, Mode: replaceexec.ModeReview, Plan: plan}, d)
	if rev.Refused != "" || rev.Digest == "" {
		t.Fatalf("%+v", rev)
	}
	appeared = true
	res := handle(context.Background(), replaceexec.Request{Version: 1, Mode: replaceexec.ModeApply, Plan: plan, Digest: rev.Digest, ConfirmSerial: "CTRL1"}, d)
	if res.Refused == "" || len(w.ran) != 0 {
		t.Fatalf("%+v ran=%q", res, w.ran)
	}
}

func TestAControllerSerialEqualToAnotherDisksSerialDoesNotConfirm(t *testing.T) {
	w := newWorld()
	res := handle(context.Background(), replaceexec.Request{Version: 1, Mode: replaceexec.ModeReview, Plan: plan}, nvmeWorldWith(t, w, func() bool { return true }, storageinfo.KindSerial))
	if !strings.Contains(res.Refused, "no label serial that tells it apart") || res.Digest != "" {
		t.Fatalf("%+v", res)
	}
}

// Codex review of #232, finding 5: the digest binds the confirming serial.
// Only the controller serial changes between review and apply (unique both
// times); the stale digest is refused and nothing runs.
func TestTheDigestBindsTheControllerSerial(t *testing.T) {
	w := newWorld()
	serial := "CTRL1"
	d := w.deps(t)
	graph := d.graph
	d.graph = func(ctx context.Context) (storageinfo.Graph, error) {
		g, err := graph(ctx)
		for i := range g.Nodes {
			if g.Nodes[i].Name == "vdx" {
				g.Nodes[i].PersistentID = "nvme-uuid:uuid.12345678-1234-1234-1234-123456789abc"
				g.Nodes[i].Identifiers = []storageinfo.Identifier{{Kind: storageinfo.KindControllerSerial, Value: serial}, {Kind: "by-id", Value: "virtio-NEW1"}}
			}
		}
		return g, err
	}
	rev := handle(context.Background(), replaceexec.Request{Version: 1, Mode: replaceexec.ModeReview, Plan: plan}, d)
	if rev.Refused != "" || rev.Digest == "" {
		t.Fatalf("%+v", rev)
	}
	serial = "CTRL2"
	res := handle(context.Background(), replaceexec.Request{Version: 1, Mode: replaceexec.ModeApply, Plan: plan, Digest: rev.Digest, ConfirmSerial: "CTRL2"}, d)
	if res.Refused == "" || len(w.ran) != 0 {
		t.Fatalf("stale digest accepted: %+v ran=%q", res, w.ran)
	}
	again := handle(context.Background(), replaceexec.Request{Version: 1, Mode: replaceexec.ModeReview, Plan: plan}, d)
	if again.Digest == rev.Digest {
		t.Fatal("the digest does not change with the controller serial")
	}
}
