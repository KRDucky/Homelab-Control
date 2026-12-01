// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"encoding/json"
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
				{ID: "d:vdb", Kind: "disk", Name: "vdb", DeviceNumber: "252:16", SizeBytes: 10 << 30, PersistentID: "serial:OLD",
					Identifiers: []storageinfo.Identifier{{Kind: storageinfo.KindSerial, Value: "OLD"}}},
				{ID: "d:vdx", Kind: "disk", Name: "vdx", DeviceNumber: "252:48", SizeBytes: w.newSize, PersistentID: "serial:NEW1",
					Identifiers: []storageinfo.Identifier{{Kind: storageinfo.KindSerial, Value: "NEW1"}, {Kind: "by-id", Value: "virtio-NEW1"}}},
			}}, nil
		},
		run: func(_ context.Context, argv []string) (int, string, error) {
			w.ran = append(w.ran, argv)
			return w.exit, "", nil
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
		"changed state":       func(w *world, r *replaceexec.Request) { r.Digest = strings.Repeat("0", 64) },
		"wrong serial":        func(w *world, r *replaceexec.Request) { r.ConfirmSerial = "OLD" },
		"no serial":           func(w *world, r *replaceexec.Request) { r.ConfirmSerial = "" },
		"disk now in use":     func(w *world, r *replaceexec.Request) { w.blocks = append(w.blocks, storagetools.BlockDevice{KName: "vdx", FSType: "ext4", UUID: "9"}) },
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
