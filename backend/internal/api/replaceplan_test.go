// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"homelab-control/backend/internal/broker/proto"
	"net/http"
	"strings"
	"testing"
	"time"

	"homelab-control/backend/internal/auth"
	"homelab-control/backend/internal/replaceplan"
	"homelab-control/backend/internal/storageinfo"
	"homelab-control/backend/internal/storagetools"
)

func replaceHarness(t *testing.T, scopes []string) *harness {
	t.Helper()
	u := uint64(0)
	fb := &fakeBroker{results: map[string]any{
		"zfs.status": storagetools.ZFSReport{Pools: []storagetools.ZFSPool{{Name: "tank", Health: "ONLINE", Vdevs: []storagetools.ZFSVdev{
			{Name: "tank", Depth: 0, State: "ONLINE", Read: &u},
			{Name: "mirror-0", Depth: 1, State: "ONLINE"},
			{Name: "vdb", Depth: 2, State: "ONLINE"},
			{Name: "vdc", Depth: 2, State: "ONLINE"},
		}}}, Datasets: []storagetools.ZFSDataset{}},
		// The probe sees a filesystem on another disk only; the new disk is blank.
		"storage.probe": storageProbeResult{Blocks: []storagetools.BlockDevice{{KName: "vdb", FSType: "zfs_member", UUID: "123"}}},
	}}
	h := harnessWith(t, fb, scopes)
	h.srv.storageCollect = func(context.Context) (storageinfo.Graph, error) {
		return storageinfo.Graph{Nodes: []storageinfo.Node{
			{ID: "d:vdb", Kind: storageinfo.KindBlock, Name: "vdb", SizeBytes: 10 << 30, PersistentID: "serial:OLD",
				Identifiers: []storageinfo.Identifier{{Kind: storageinfo.KindSerial, Value: "OLD"}}},
			{ID: "d:vdx", Kind: storageinfo.KindBlock, Name: "vdx", SizeBytes: 20 << 30, PersistentID: "serial:NEW",
				Identifiers: []storageinfo.Identifier{{Kind: storageinfo.KindSerial, Value: "NEW"}, {Kind: "by-id", Value: "virtio-NEW"}}},
		}, Notes: []string{storageinfo.NoteSignaturesNotProbed}}, nil
	}
	return h
}

func TestReplacePlanReturnsStepsAndRunsNothing(t *testing.T) {
	h := replaceHarness(t, []string{auth.ScopeStorageRead, auth.ScopeZFSRead, auth.ScopeStorageProbe})
	body := `{"technology":"zfs","target":"tank","member":"vdb","new":"virtio-NEW"}`
	rr := h.do("POST", "/api/v1/storage/replace/plan", body, packagesHeaders(h))
	if rr.Code != http.StatusOK {
		t.Fatalf("%d %s", rr.Code, rr.Body)
	}
	var rep replaceplan.Report
	if err := json.Unmarshal(rr.Body.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if !rep.OK || rep.Executes || rep.Old == nil || rep.Old.Serial != "OLD" {
		t.Fatalf("%+v", rep)
	}
	found := false
	for _, s := range rep.Steps {
		if s.Executable {
			t.Fatal("executable step")
		}
		found = found || strings.Join(s.Command, " ") == "zpool replace tank vdb /dev/disk/by-id/virtio-NEW"
	}
	if !found {
		t.Fatalf("steps %+v", rep.Steps)
	}
	if a := h.audit.String(); !strings.Contains(a, "storage.replace.plan") || !strings.Contains(a, "technology=zfs") || strings.Contains(a, "virtio-NEW") {
		t.Fatalf("audit %s", a)
	}
}

func TestReplacePlanRefusals(t *testing.T) {
	h := replaceHarness(t, []string{auth.ScopeStorageRead})
	body := `{"technology":"zfs","target":"tank","member":"vdb","new":"virtio-NEW"}`
	if rr := h.do("POST", "/api/v1/storage/replace/plan", body, packagesHeaders(h)); rr.Code != http.StatusForbidden {
		t.Fatalf("without zfs.read: %d %s", rr.Code, rr.Body)
	}
	if rr := h.do("POST", "/api/v1/storage/replace/plan", body, map[string]string{"Origin": testOrigin}); rr.Code != http.StatusForbidden {
		t.Fatalf("without CSRF: %d", rr.Code)
	}
	h = replaceHarness(t, []string{auth.ScopeStorageRead, auth.ScopeZFSRead})
	for _, bad := range []string{`{"technology":"lvm","target":"x","member":"y","new":"z"}`, `{"technology":"zfs","extra":1}`, `not json`} {
		if rr := h.do("POST", "/api/v1/storage/replace/plan", bad, packagesHeaders(h)); rr.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", bad, rr.Code)
		}
	}
}

// Without storage.probe the new disk's signatures are not probed, so the plan
// does not certify it blank.
func TestReplacePlanNeedsProbedSignatures(t *testing.T) {
	h := replaceHarness(t, []string{auth.ScopeStorageRead, auth.ScopeZFSRead})
	rr := h.do("POST", "/api/v1/storage/replace/plan", `{"technology":"zfs","target":"tank","member":"vdb","new":"virtio-NEW"}`, packagesHeaders(h))
	var rep replaceplan.Report
	if err := json.Unmarshal(rr.Body.Bytes(), &rep); err != nil || rr.Code != http.StatusOK {
		t.Fatalf("%d %s", rr.Code, rr.Body)
	}
	unused := ""
	for _, c := range rep.Checks {
		if c.ID == "new-unused" {
			unused = c.Status + " " + c.Detail
		}
	}
	if rep.OK || !strings.HasPrefix(unused, "fail") || !strings.Contains(unused, "not probed") {
		t.Fatalf("ok=%v new-unused=%q", rep.OK, unused)
	}
}

// hc-api runs with PrivateDevices=yes, so its own graph has no
// /dev/disk/by-id names; the probe supplies them (VM finding 2026-12-01:
// every plan said "no disk named virtio-... is present").
func TestReplacePlanFindsTheNewDiskThroughTheProbesByIDLinks(t *testing.T) {
	h := replaceHarness(t, []string{auth.ScopeStorageRead, auth.ScopeZFSRead, auth.ScopeStorageProbe})
	h.srv.storageCollect = func(context.Context) (storageinfo.Graph, error) {
		return storageinfo.Graph{Nodes: []storageinfo.Node{
			{ID: "d:vdb", Kind: storageinfo.KindBlock, Name: "vdb", SizeBytes: 10 << 30, PersistentID: "serial:OLD",
				Identifiers: []storageinfo.Identifier{{Kind: storageinfo.KindSerial, Value: "OLD"}}},
			{ID: "d:vdx", Kind: storageinfo.KindBlock, Name: "vdx", SizeBytes: 20 << 30, PersistentID: "serial:NEW",
				Identifiers: []storageinfo.Identifier{{Kind: storageinfo.KindSerial, Value: "NEW"}}},
		}, Notes: []string{storageinfo.NoteSignaturesNotProbed}}, nil
	}
	fb := h.srv.broker.(*fakeBroker)
	fb.results["storage.probe"] = storageProbeResult{
		Blocks: []storagetools.BlockDevice{{KName: "vdb", FSType: "zfs_member", UUID: "123"}, {KName: "vdx"}},
		ByID:   map[string][]string{"vdx": {"virtio-NEW"}, "vdb": {"virtio-OLD"}},
	}
	rr := h.do("POST", "/api/v1/storage/replace/plan", `{"technology":"zfs","target":"tank","member":"vdb","new":"virtio-NEW"}`, packagesHeaders(h))
	var rep replaceplan.Report
	if err := json.Unmarshal(rr.Body.Bytes(), &rep); err != nil || !rep.OK {
		t.Fatalf("%d ok=%v %+v", rr.Code, rep.OK, rep.Checks)
	}
}

// The broker allows one full probe per 30 s. A second plan inside that
// window must reuse the last probe, not lose the by-id names and signatures
// (VM finding 2026-12-01: the next plan said "no disk named ... is present").
func TestReplacePlanReusesARecentProbeWhenRateLimited(t *testing.T) {
	h := replaceHarness(t, []string{auth.ScopeStorageRead, auth.ScopeZFSRead, auth.ScopeStorageProbe})
	h.srv.storageCollect = func(context.Context) (storageinfo.Graph, error) {
		return storageinfo.Graph{Nodes: []storageinfo.Node{
			{ID: "d:vdb", Kind: storageinfo.KindBlock, Name: "vdb", SizeBytes: 10 << 30, PersistentID: "serial:OLD",
				Identifiers: []storageinfo.Identifier{{Kind: storageinfo.KindSerial, Value: "OLD"}}},
			{ID: "d:vdx", Kind: storageinfo.KindBlock, Name: "vdx", SizeBytes: 20 << 30, PersistentID: "serial:NEW",
				Identifiers: []storageinfo.Identifier{{Kind: storageinfo.KindSerial, Value: "NEW"}}},
		}, Notes: []string{storageinfo.NoteSignaturesNotProbed}}, nil
	}
	fb := h.srv.broker.(*fakeBroker)
	fb.results["storage.probe"] = storageProbeResult{
		Blocks: []storagetools.BlockDevice{{KName: "vdb", Serial: "OLD", FSType: "zfs_member", UUID: "123"}, {KName: "vdx", Serial: "NEW"}},
		ByID:   map[string][]string{"vdx": {"virtio-NEW"}},
	}
	body := `{"technology":"zfs","target":"tank","member":"vdb","new":"virtio-NEW"}`
	for i, limited := range []bool{false, true} {
		if limited {
			fb.errs = map[string]error{}
			fb.errs["storage.probe"] = &proto.Error{Code: proto.CodeRateLimited, Message: "storage probe rate-limited; retry shortly"}
		}
		rr := h.do("POST", "/api/v1/storage/replace/plan", body, packagesHeaders(h))
		var rep replaceplan.Report
		if err := json.Unmarshal(rr.Body.Bytes(), &rep); err != nil || !rep.OK {
			t.Fatalf("plan %d: %d ok=%v %+v %v", i, rr.Code, rep.OK, rep.Checks, rep.Notes)
		}
	}
}

func TestReplaceLocateNamesTheFailingDisksPool(t *testing.T) {
	h := replaceHarness(t, []string{auth.ScopeStorageRead, auth.ScopeZFSRead})
	rr := h.do("POST", "/api/v1/storage/replace/locate", `{"disk":"vdb"}`, packagesHeaders(h))
	var resp replaceLocateResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil || rr.Code != 200 {
		t.Fatalf("%d %s", rr.Code, rr.Body)
	}
	if len(resp.Memberships) != 1 || resp.Memberships[0] != (replaceplan.Membership{Technology: "zfs", Target: "tank", Member: "vdb", State: "ONLINE"}) {
		t.Fatalf("%+v", resp)
	}
	// md and btrfs were not read without their scopes, and the page says so.
	if len(resp.Notes) != 2 {
		t.Fatalf("notes %q", resp.Notes)
	}
	for _, body := range []string{`{"disk":"../sda"}`, `{"disk":"vdb","x":1}`, `{}`} {
		if rr := h.do("POST", "/api/v1/storage/replace/locate", body, packagesHeaders(h)); rr.Code != 400 {
			t.Errorf("%s: %d", body, rr.Code)
		}
	}
}

// probeScript answers storage.probe from a script and everything else from
// the fake broker.
type probeScript struct {
	*fakeBroker
	answers []func(out any) error
	calls   int
}

func (p *probeScript) Call(ctx context.Context, op string, actor proto.Actor, out any) error {
	if op != "storage.probe" {
		return p.fakeBroker.Call(ctx, op, actor, out)
	}
	p.calls++
	a := p.answers[min(p.calls, len(p.answers))-1]
	return a(out)
}

// The guided swap plans seconds after the new drive appears, within the
// broker's 30 s probe window. A reused probe taken before the drive was
// inserted has no by-id name for it, so the plan must wait for a fresh probe
// instead of failing "probe storage first".
func TestReplacePlanWaitsForAProbeThatSeesTheNewDisk(t *testing.T) {
	oldEvery, oldFor := probeRetryEvery, probeRetryFor
	probeRetryEvery, probeRetryFor = time.Millisecond, time.Second
	defer func() { probeRetryEvery, probeRetryFor = oldEvery, oldFor }()

	h := replaceHarness(t, []string{auth.ScopeStorageRead, auth.ScopeZFSRead, auth.ScopeStorageProbe})
	inserted := false
	h.srv.storageCollect = func(context.Context) (storageinfo.Graph, error) {
		nodes := []storageinfo.Node{{ID: "d:vdb", Kind: storageinfo.KindBlock, Name: "vdb", SizeBytes: 10 << 30, PersistentID: "serial:OLD",
			Identifiers: []storageinfo.Identifier{{Kind: storageinfo.KindSerial, Value: "OLD"}}}}
		if inserted {
			nodes = append(nodes, storageinfo.Node{ID: "d:vdx", Kind: storageinfo.KindBlock, Name: "vdx", SizeBytes: 20 << 30, PersistentID: "serial:NEW",
				Identifiers: []storageinfo.Identifier{{Kind: storageinfo.KindSerial, Value: "NEW"}}})
		}
		return storageinfo.Graph{Nodes: nodes, Notes: []string{storageinfo.NoteSignaturesNotProbed}}, nil
	}
	answer := func(res storageProbeResult) func(any) error {
		return func(out any) error {
			b, _ := json.Marshal(res)
			return json.Unmarshal(b, out)
		}
	}
	limited := func(any) error {
		return &proto.Error{Code: proto.CodeRateLimited, Message: "storage probe rate-limited; retry shortly"}
	}
	before := storageProbeResult{Blocks: []storagetools.BlockDevice{{KName: "vdb", FSType: "zfs_member", UUID: "1"}}, ByID: map[string][]string{"vdb": {"virtio-OLD"}}}
	after := storageProbeResult{Blocks: []storagetools.BlockDevice{{KName: "vdb", FSType: "zfs_member", UUID: "1"}, {KName: "vdx"}},
		ByID: map[string][]string{"vdb": {"virtio-OLD"}, "vdx": {"virtio-NEW"}}}
	ps := &probeScript{fakeBroker: h.srv.broker.(*fakeBroker), answers: []func(any) error{answer(before), limited, limited, answer(after)}}
	h.srv.broker = ps

	// The guide's lookup probes first (the drive is not in yet).
	if rr := h.do("POST", "/api/v1/storage/replace/locate", `{"disk":"vdb"}`, packagesHeaders(h)); rr.Code != 200 {
		t.Fatalf("locate %d", rr.Code)
	}
	inserted = true
	rr := h.do("POST", "/api/v1/storage/replace/plan", `{"technology":"zfs","target":"tank","member":"vdb","new":"serial:NEW"}`, packagesHeaders(h))
	var rep replaceplan.Report
	if err := json.Unmarshal(rr.Body.Bytes(), &rep); err != nil || !rep.OK || rep.New == nil || rep.New.ByID != "virtio-NEW" {
		t.Fatalf("%d ok=%v %+v notes=%q", rr.Code, rep.OK, rep.Checks, rep.Notes)
	}
	if ps.calls != 4 {
		t.Fatalf("probe calls %d, want 4 (one, then two refusals, then a fresh probe)", ps.calls)
	}
}

// VM finding (Debian 13, guided swap): the md disk vdc was pulled, then the
// new Btrfs disk was inserted and got the name vdc. The probe reused from the
// broker's rate-limit window still described the pulled disk under that name,
// so the plan named the new disk virtio-HCMD2 and refused it as a RAID member.
// A reused probe must be of the same disk, not only the same kernel name.
func TestReplacePlanDoesNotReuseAProbeOfAPulledDiskWithTheSameName(t *testing.T) {
	oldEvery, oldFor := probeRetryEvery, probeRetryFor
	probeRetryEvery, probeRetryFor = time.Millisecond, time.Second
	defer func() { probeRetryEvery, probeRetryFor = oldEvery, oldFor }()

	h := replaceHarness(t, []string{auth.ScopeStorageRead, auth.ScopeZFSRead, auth.ScopeStorageProbe})
	size := uint64(10 << 30)
	disk := func(name, serial string) storageinfo.Node {
		return storageinfo.Node{ID: "d:" + name, Kind: storageinfo.KindBlock, Name: name, SizeBytes: size, PersistentID: "serial:" + serial,
			Identifiers: []storageinfo.Identifier{{Kind: storageinfo.KindSerial, Value: serial}}}
	}
	swapped := false
	h.srv.storageCollect = func(context.Context) (storageinfo.Graph, error) {
		second := disk("vdc", "PULLED")
		if swapped {
			second = disk("vdc", "NEW")
		}
		return storageinfo.Graph{Nodes: []storageinfo.Node{disk("vdb", "OLD"), second}, Notes: []string{storageinfo.NoteSignaturesNotProbed}}, nil
	}
	answer := func(res storageProbeResult) func(any) error {
		return func(out any) error {
			b, _ := json.Marshal(res)
			return json.Unmarshal(b, out)
		}
	}
	limited := func(any) error {
		return &proto.Error{Code: proto.CodeRateLimited, Message: "storage probe rate-limited; retry shortly"}
	}
	oldRow := storagetools.BlockDevice{KName: "vdb", Serial: "OLD", Size: &size, FSType: "zfs_member", UUID: "1"}
	before := storageProbeResult{Blocks: []storagetools.BlockDevice{oldRow, {KName: "vdc", Serial: "PULLED", Size: &size, FSType: "linux_raid_member", UUID: "2"}},
		ByID: map[string][]string{"vdb": {"virtio-OLD"}, "vdc": {"virtio-PULLED"}}}
	after := storageProbeResult{Blocks: []storagetools.BlockDevice{oldRow, {KName: "vdc", Serial: "NEW", Size: &size}},
		ByID: map[string][]string{"vdb": {"virtio-OLD"}, "vdc": {"virtio-NEW"}}}
	ps := &probeScript{fakeBroker: h.srv.broker.(*fakeBroker), answers: []func(any) error{answer(before), limited, answer(after)}}
	h.srv.broker = ps

	if rr := h.do("POST", "/api/v1/storage/replace/locate", `{"disk":"vdb"}`, packagesHeaders(h)); rr.Code != 200 {
		t.Fatalf("locate %d", rr.Code)
	}
	swapped = true
	rr := h.do("POST", "/api/v1/storage/replace/plan", `{"technology":"zfs","target":"tank","member":"vdb","new":"serial:NEW"}`, packagesHeaders(h))
	var rep replaceplan.Report
	if err := json.Unmarshal(rr.Body.Bytes(), &rep); err != nil || !rep.OK || rep.New == nil || rep.New.ByID != "virtio-NEW" {
		t.Fatalf("%d ok=%v new=%+v %+v", rr.Code, rep.OK, rep.New, rep.Checks)
	}
	if ps.calls != 3 {
		t.Fatalf("probe calls %d, want 3 (one, a refusal, then a fresh probe)", ps.calls)
	}
}

func TestCoversDisksMatchesIdentity(t *testing.T) {
	size, other := uint64(1<<30), uint64(2<<30)
	node := func(serial string) storageinfo.Graph {
		n := storageinfo.Node{Kind: storageinfo.KindBlock, Name: "sdb", SizeBytes: size}
		if serial != "" {
			n.Identifiers = []storageinfo.Identifier{{Kind: storageinfo.KindSerial, Value: serial}}
		}
		return storageinfo.Graph{Nodes: []storageinfo.Node{n, {Kind: "partition", Name: "sdb1"}}}
	}
	probe := func(serial string, sz *uint64) storageProbeResult {
		return storageProbeResult{Blocks: []storagetools.BlockDevice{{KName: "sdb", Serial: serial, Size: sz}}}
	}
	for _, c := range []struct {
		name string
		p    storageProbeResult
		g    storageinfo.Graph
		want bool
	}{
		{"same serial", probe("A", &size), node("A"), true},
		{"name reused by another disk", probe("A", &size), node("B"), false},
		{"probe has no serial for a disk with one", probe("", &size), node("A"), false},
		{"no serial: same size", probe("", &size), node(""), true},
		{"no serial: other size", probe("", &other), node(""), false},
		{"no serial: size unknown", probe("", nil), node(""), false},
		{"disk missing from the probe", storageProbeResult{}, node("A"), false},
	} {
		if got := coversDisks(c.p, c.g); got != c.want {
			t.Errorf("%s: got %v", c.name, got)
		}
	}
}
