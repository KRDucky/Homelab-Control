// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package ops

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"homelab-control/backend/internal/audit"
	"homelab-control/backend/internal/broker/proto"
	. "homelab-control/backend/internal/broker/types"
	"homelab-control/backend/internal/broker/writes"
	"homelab-control/backend/internal/partplan"
	"homelab-control/backend/internal/storageapply"
	"homelab-control/backend/internal/storagecap"
)

const ext4TestByID = "/dev/disk/by-id/wwn-0x5000cca252c8d2a1"

const ext4TestWWN = "naa.5000cca252c8d2a1"

const testDiskBytes = 8 << 20

// applyHost is a fake storageapply.Host: fact(n) is the device state at the
// n-th inspection.
func (*applyHost) DevExists(string) (bool, error) { return false, nil }

type applyHost struct {
	storageapply.MountFS // NoMountFS unless a mount test sets it
	mu                   sync.Mutex
	fact                 func(n int) storageapply.DeviceFact
	n                    int
	exit                 int
	runErr               error
	readBack             []byte
	writes               [][]string
	entered              chan struct{}
	release              chan struct{}
	pinErr               error // Pin refuses (C-3-1: another opener)
}

func readyFact() storageapply.DeviceFact {
	// The disk reports the identity the tests review (storageapply C-3-1 check).
	return storageapply.DeviceFact{BlockDevice: true, Rdev: "254:0", Identities: []string{"wwn:5000cca252c8d2a1", "serial:mmvtestdisk01"}}
}

func (h *applyHost) Inspect(string) (storageapply.DeviceFact, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.n++
	if h.fact == nil {
		return readyFact(), nil
	}
	return h.fact(h.n), nil
}

func (h *applyHost) Geometry(string) (uint64, uint64, error) { return 512, testDiskBytes, nil }

func (h *applyHost) Tooling(kind string) storagecap.Tooling {
	if storageapply.MountKind(kind) {
		kind = "systemctl"
	}
	if t := storageapply.MkfsTool(kind); t != "" {
		kind = t
	}
	return storagecap.Tooling{Family: "debian", Required: []storagecap.ToolItem{{ID: kind, Installed: true}}}
}

func (h *applyHost) Pin(string, string, []string) (*os.File, error) {
	if h.pinErr != nil {
		return nil, h.pinErr
	}
	return os.Open(os.DevNull)
}

func (h *applyHost) Run(_ context.Context, argv []string, _ []byte, _ time.Duration, _ *os.File) (int, []byte, error) {
	if !storageapply.ValidArgv(argv) {
		panic("argv outside the grammar")
	}
	if argv[0] == "systemctl" {
		if m, ok := h.MountFS.(*memMounts); ok {
			return m.systemctl(argv), nil, nil
		}
		panic("systemctl without a mount fixture")
	}
	if argv[1] == "--json" {
		if h.readBack != nil {
			return 0, h.readBack, nil
		}
		return 0, sfdiskJSON(partSlice()), nil
	}
	h.mu.Lock()
	h.writes = append(h.writes, argv)
	first := len(h.writes) == 1
	h.mu.Unlock()
	if first && h.entered != nil {
		close(h.entered)
		<-h.release
	}
	return h.exit, nil, h.runErr
}

func (h *applyHost) ran() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.writes)
}

type applyEnv struct {
	env   *Env
	host  *applyHost
	calls int
	down  bool // the helper does not answer
}

// newApplyEnv wires the broker ops to the real helper logic
// (storageapply.Handle) over a fake host and a temporary write lock.
func newApplyEnv(t *testing.T) *applyEnv {
	t.Helper()
	jp := filepath.Join(t.TempDir(), "operations.jsonl")
	l, err := audit.Open(jp)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	fw, err := writes.New(l, jp)
	if err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(t.TempDir(), "write.lock")
	e := &applyEnv{host: &applyHost{MountFS: storageapply.NoMountFS{}}}
	e.env = &Env{
		Writes: fw,
		Actor:  proto.Actor{User: "alice", Session: "sess-a", RequestID: "r1", StepUpAt: time.Now().Unix()},
		StorageApply: func(ctx context.Context, req storageapply.Request) (storageapply.Result, error) {
			e.calls++
			if e.down {
				return storageapply.Result{}, errors.New("connection refused")
			}
			// Round-trip through JSON like the socket does.
			b, _ := json.Marshal(req)
			var got storageapply.Request
			if err := json.Unmarshal(b, &got); err != nil {
				t.Fatal(err)
			}
			return storageapply.Handle(ctx, e.host, got, lock), nil
		},
	}
	return e
}

func ext4Raw(byID, kind, value string) json.RawMessage {
	b, _ := json.Marshal(ext4FormatArgs{ByID: byID, IdentityKind: kind, IdentityValue: value, Confirm: []string{"format"}})
	return b
}

func ext4ApplyRaw(byID, kind, value, token string) json.RawMessage {
	b, _ := json.Marshal(ext4FormatApplyArgs{ByID: byID, IdentityKind: kind, IdentityValue: value, Confirm: []string{"format"}, Token: token})
	return b
}

func ext4Plan(t *testing.T, e *applyEnv) Ext4FormatPlan {
	t.Helper()
	got, err := ext4FormatPlan(context.Background(), e.env, ext4Raw(ext4TestByID, "wwn", ext4TestWWN))
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	return got.(Ext4FormatPlan)
}

func ext4Apply(t *testing.T, e *applyEnv, token string) Ext4FormatOutcome {
	t.Helper()
	got, err := ext4FormatApply(context.Background(), e.env, ext4ApplyRaw(ext4TestByID, "wwn", ext4TestWWN, token))
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	return got.(Ext4FormatOutcome)
}

func partSlice() []partplan.Slice {
	return []partplan.Slice{{StartBytes: 1 << 20, SizeBytes: 2 << 20, FSType: "ext4"}}
}

// sfdiskJSON is `sfdisk --json` output for the table GPTScript writes.
func sfdiskJSON(parts []partplan.Slice) []byte {
	rows, err := partplan.GPTRows(partplan.Request{DiskBytes: testDiskBytes, Parts: parts}, 512)
	if err != nil {
		panic(err)
	}
	type entry struct {
		Start uint64 `json:"start"`
		Size  uint64 `json:"size"`
		Type  string `json:"type"`
	}
	tbl := struct {
		Label      string  `json:"label"`
		Partitions []entry `json:"partitions"`
	}{Label: "gpt"}
	for _, r := range rows {
		tbl.Partitions = append(tbl.Partitions, entry{r.Start, r.Size, r.Type})
	}
	b, _ := json.Marshal(map[string]any{"partitiontable": tbl})
	return b
}

func partRaw(parts []partplan.Slice) json.RawMessage {
	b, _ := json.Marshal(partApplyArgs{ByID: ext4TestByID, IdentityKind: "wwn", IdentityValue: ext4TestWWN,
		Confirm: []string{"partition"}, DiskBytes: testDiskBytes, Parts: parts})
	return b
}

func partApplyRaw(parts []partplan.Slice, token string) json.RawMessage {
	b, _ := json.Marshal(partApplyApplyArgs{ByID: ext4TestByID, IdentityKind: "wwn", IdentityValue: ext4TestWWN,
		Confirm: []string{"partition"}, DiskBytes: testDiskBytes, Parts: parts, Token: token})
	return b
}

func TestExt4FormatPlanAndApplyThroughTheHelper(t *testing.T) {
	e := newApplyEnv(t)
	p := ext4Plan(t, e)
	if !p.StepUpRequired || p.Risk != RiskDestructive || p.Token == "" || p.Rdev != "254:0" || p.IdentityKind != "wwn" {
		t.Fatalf("%+v", p)
	}
	out := ext4Apply(t, e, p.Token)
	if out.Outcome != OutcomeSucceeded || e.host.ran() != 1 || strings.Join(e.host.writes[0], " ") != "mkfs.ext4 -q -- "+ext4TestByID {
		t.Fatalf("%+v writes %v", out, e.host.writes)
	}
	entries, err := e.env.Writes.Read()
	if err != nil || len(entries) != 1 || entries[0].Final == nil || entries[0].Final.Outcome != OutcomeSucceeded ||
		entries[0].Final.ExitCode == nil || *entries[0].Final.ExitCode != 0 {
		t.Fatalf("journal %v %+v", err, entries)
	}
	if _, err := ext4FormatApply(context.Background(), e.env, ext4ApplyRaw(ext4TestByID, "wwn", ext4TestWWN, p.Token)); code(err) != proto.CodeInvalidToken {
		t.Fatalf("replay: %v", err)
	}
}

func TestStorageWriteStepUpDoesNotConsume(t *testing.T) {
	e := newApplyEnv(t)
	p := ext4Plan(t, e)
	e.env.Actor.StepUpAt = 0
	if _, err := ext4FormatApply(context.Background(), e.env, ext4ApplyRaw(ext4TestByID, "wwn", ext4TestWWN, p.Token)); code(err) != proto.CodeStepUpRequired {
		t.Fatalf("step-up: %v", err)
	}
	if e.env.Writes.Outstanding() != 1 || e.host.ran() != 0 {
		t.Fatal("token consumed or mkfs ran")
	}
}

func TestExt4FormatRefusesWeakIdentityAndBadPath(t *testing.T) {
	e := newApplyEnv(t)
	for _, raw := range []json.RawMessage{
		ext4Raw(ext4TestByID, "by-id", ext4TestByID),
		ext4Raw(ext4TestByID, "kernel", "vda"),
		ext4Raw("/dev/vda", "wwn", ext4TestWWN),
		ext4Raw(ext4TestByID, "serial", "ab"),
		ext4Raw("/dev/disk/by-id/virtio-mmvtestdisk01", "wwn", ext4TestWWN),
	} {
		if _, err := ext4FormatPlan(context.Background(), e.env, raw); code(err) != proto.CodeBadRequest {
			t.Fatalf("accepted %s: %v", raw, err)
		}
	}
	b, _ := json.Marshal(ext4FormatArgs{ByID: ext4TestByID, IdentityKind: "wwn", IdentityValue: ext4TestWWN, Confirm: []string{"force"}})
	if _, err := ext4FormatPlan(context.Background(), e.env, b); code(err) != proto.CodeBadRequest {
		t.Fatal(err)
	}
	if e.calls != 0 {
		t.Fatal("the helper was asked about an invalid request")
	}
}

func TestExt4FormatIdentitySwapDoesNotFormat(t *testing.T) {
	e := newApplyEnv(t)
	p := ext4Plan(t, e)
	if _, err := ext4FormatApply(context.Background(), e.env, ext4ApplyRaw(ext4TestByID, "wwn", "naa.5000cca2deadbeef", p.Token)); code(err) != proto.CodeBadRequest {
		t.Fatalf("identity swap: %v", err)
	}
	if e.env.Writes.Outstanding() != 1 || e.host.ran() != 0 {
		t.Fatal("token consumed or mkfs ran")
	}
}

func TestExt4FormatPathSwapIsAConflict(t *testing.T) {
	e := newApplyEnv(t)
	p := ext4Plan(t, e)
	other := ext4TestByID + "-part1"
	if _, err := ext4FormatApply(context.Background(), e.env, ext4ApplyRaw(other, "wwn", ext4TestWWN, p.Token)); code(err) != proto.CodeConflict {
		t.Fatalf("swap: %v", err)
	}
	if entries, _ := e.env.Writes.Read(); len(entries) != 0 || e.host.ran() != 0 {
		t.Fatal("journaled or ran after a path swap")
	}
}

func TestStorageWriteRefusesIneligibleDisks(t *testing.T) {
	mounted := storageapply.DeviceFact{BlockDevice: true, Mounted: true, Rdev: "254:0"}
	for name, f := range map[string]storageapply.DeviceFact{
		"file": {}, "mounted": mounted, "holders": {BlockDevice: true, HasHolders: true, Rdev: "254:0"},
	} {
		e := newApplyEnv(t)
		e.host.fact = func(int) storageapply.DeviceFact { return f }
		if _, err := ext4FormatPlan(context.Background(), e.env, ext4Raw(ext4TestByID, "wwn", ext4TestWWN)); code(err) != proto.CodePolicyDenied {
			t.Fatalf("%s: %v", name, err)
		}
	}
	// Mounted by the time of apply: refused before the intent.
	e := newApplyEnv(t)
	p := ext4Plan(t, e)
	e.host.fact = func(int) storageapply.DeviceFact { return mounted }
	if _, err := ext4FormatApply(context.Background(), e.env, ext4ApplyRaw(ext4TestByID, "wwn", ext4TestWWN, p.Token)); code(err) != proto.CodePolicyDenied {
		t.Fatalf("mounted at apply: %v", err)
	}
	// Mounted after the broker's check, before the helper's: failed, nothing ran, journaled.
	e = newApplyEnv(t)
	p = ext4Plan(t, e)
	e.host.fact = func(n int) storageapply.DeviceFact {
		if n <= 2 {
			return readyFact()
		}
		return mounted
	}
	out := ext4Apply(t, e, p.Token)
	if out.Outcome != OutcomeFailed || e.host.ran() != 0 || !strings.Contains(out.Message, "Nothing was formatted") || len(out.Recovery) == 0 {
		t.Fatalf("%+v ran %d", out, e.host.ran())
	}
	if entries, _ := e.env.Writes.Read(); len(entries) != 1 || entries[0].Final == nil || entries[0].Final.Outcome != OutcomeFailed {
		t.Fatalf("journal %+v", entries)
	}
}

func TestStorageWriteFailuresAreUncertain(t *testing.T) {
	for name, set := range map[string]func(e *applyEnv){
		"non-zero": func(e *applyEnv) { e.host.exit = 1 },
		"timeout":  func(e *applyEnv) { e.host.runErr = storageapply.ErrTimeout },
	} {
		e := newApplyEnv(t)
		p := ext4Plan(t, e)
		set(e)
		out := ext4Apply(t, e, p.Token)
		if out.Outcome != OutcomeUncertain || len(out.Recovery) == 0 || e.host.ran() != 1 {
			t.Errorf("%s: %+v", name, out)
		}
	}
}

func TestStorageWriteHelperDown(t *testing.T) {
	e := newApplyEnv(t)
	e.down = true
	if _, err := ext4FormatPlan(context.Background(), e.env, ext4Raw(ext4TestByID, "wwn", ext4TestWWN)); code(err) != proto.CodeUnavailable {
		t.Fatalf("plan: %v", err)
	}
	// Down after the intent: uncertain, journaled, not retried.
	e = newApplyEnv(t)
	p := ext4Plan(t, e)
	inner := e.env.StorageApply
	e.env.StorageApply = func(ctx context.Context, req storageapply.Request) (storageapply.Result, error) {
		if req.Mode == storageapply.ModeApply {
			return storageapply.Result{}, errors.New("reset")
		}
		return inner(ctx, req)
	}
	out := ext4Apply(t, e, p.Token)
	if out.Outcome != OutcomeUncertain || !strings.Contains(out.Message, "not retried") {
		t.Fatalf("%+v", out)
	}
	if entries, _ := e.env.Writes.Read(); len(entries) != 1 || entries[0].Final.Outcome != OutcomeUncertain {
		t.Fatalf("journal %+v", entries)
	}
}

func TestStorageWriteNeedsTheJournal(t *testing.T) {
	e := newApplyEnv(t)
	fw, err := writes.New(nil, "")
	if err != nil {
		t.Fatal(err)
	}
	tok, _, err := fw.Mint(writes.Binding{Op: ext4FormatOpName, Action: ext4FormatAction, Target: "wwn:" + ext4TestWWN,
		Actor: "alice", Session: "sess-a", StateDigest: storageapply.Review(e.host, storageapply.Request{Version: 1, Kind: storageapply.KindMkfsExt4,
			Device: storageapply.Device{ByID: ext4TestByID, IdentityKind: "wwn", IdentityValue: ext4TestWWN}}).Digest, Risk: RiskDestructive})
	if err != nil {
		t.Fatal(err)
	}
	e.env.Writes = fw
	if _, err := ext4FormatApply(context.Background(), e.env, ext4ApplyRaw(ext4TestByID, "wwn", ext4TestWWN, tok)); code(err) != proto.CodeUnavailable {
		t.Fatalf("journal: %v", err)
	}
	if e.host.ran() != 0 {
		t.Fatal("mkfs ran without a journal")
	}
	e.env.Writes = nil
	if _, err := ext4FormatPlan(context.Background(), e.env, ext4Raw(ext4TestByID, "wwn", ext4TestWWN)); code(err) != proto.CodeUnavailable {
		t.Fatalf("plan without journal: %v", err)
	}
}

// Two by-id aliases of one disk (WWN and serial) have different identity
// locks; the helper's host-wide write lock keeps the second from running.
func TestStorageWriteAliasesRunOneAtATime(t *testing.T) {
	e := newApplyEnv(t)
	wwn := ext4Plan(t, e)
	serialByID := "/dev/disk/by-id/virtio-mmvtestdisk01"
	sp, err := ext4FormatPlan(context.Background(), e.env, ext4Raw(serialByID, "serial", "mmvtestdisk01"))
	if err != nil {
		t.Fatal(err)
	}
	e.host.entered, e.host.release = make(chan struct{}), make(chan struct{})
	done := make(chan Ext4FormatOutcome, 1)
	go func() { done <- ext4Apply(t, e, wwn.Token) }()
	<-e.host.entered
	got, err := ext4FormatApply(context.Background(), e.env, ext4ApplyRaw(serialByID, "serial", "mmvtestdisk01", sp.(Ext4FormatPlan).Token))
	close(e.host.release)
	first := <-done
	if err != nil {
		t.Fatal(err)
	}
	second := got.(Ext4FormatOutcome)
	if first.Outcome != OutcomeSucceeded || second.Outcome != OutcomeFailed || !strings.Contains(second.Message, "another storage write") || e.host.ran() != 1 {
		t.Fatalf("first %+v second %+v ran %d", first, second, e.host.ran())
	}
}

// The same identity is refused by the broker lock before the helper is asked.
func TestStorageWriteIdentityLock(t *testing.T) {
	e := newApplyEnv(t)
	p := ext4Plan(t, e)
	unlock, err := e.env.Writes.Lock(storageApplyLock("wwn:" + ext4TestWWN))
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if _, err := ext4FormatPlan(context.Background(), e.env, ext4Raw(ext4TestByID, "wwn", ext4TestWWN)); code(err) != proto.CodeBusy {
		t.Fatalf("plan: %v", err)
	}
	if _, err := ext4FormatApply(context.Background(), e.env, ext4ApplyRaw(ext4TestByID, "wwn", ext4TestWWN, p.Token)); code(err) != proto.CodeBusy {
		t.Fatalf("apply: %v", err)
	}
}

func TestPartitionPlanAndApplyReadsBack(t *testing.T) {
	e := newApplyEnv(t)
	got, err := partApplyPlan(context.Background(), e.env, partRaw(partSlice()))
	if err != nil {
		t.Fatal(err)
	}
	p := got.(PartitionWritePlan)
	if p.SliceCount != 1 || p.Rdev != "254:0" || !p.StepUpRequired {
		t.Fatalf("%+v", p)
	}
	res, err := partApplyApply(context.Background(), e.env, partApplyRaw(partSlice(), p.Token))
	if err != nil {
		t.Fatal(err)
	}
	out := res.(PartitionWriteOutcome)
	if out.Outcome != OutcomeSucceeded || !strings.Contains(out.Message, "reads back the planned table (1 partitions)") ||
		strings.Join(e.host.writes[0], " ") != "sfdisk --wipe=always --wipe-partitions=always -- "+ext4TestByID {
		t.Fatalf("%+v %v", out, e.host.writes)
	}
}

func TestPartitionReadBackMismatchIsUncertain(t *testing.T) {
	e := newApplyEnv(t)
	e.host.readBack = sfdiskJSON([]partplan.Slice{{StartBytes: 1 << 20, SizeBytes: 1 << 20, FSType: "ext4"}})
	got, err := partApplyPlan(context.Background(), e.env, partRaw(partSlice()))
	if err != nil {
		t.Fatal(err)
	}
	res, err := partApplyApply(context.Background(), e.env, partApplyRaw(partSlice(), got.(PartitionWritePlan).Token))
	if err != nil {
		t.Fatal(err)
	}
	if out := res.(PartitionWriteOutcome); out.Outcome != OutcomeUncertain || !strings.Contains(out.Message, "could not be confirmed") || len(out.Recovery) == 0 {
		t.Fatalf("%+v", out)
	}
}

func TestPartitionLayoutSwapDoesNotRun(t *testing.T) {
	e := newApplyEnv(t)
	got, err := partApplyPlan(context.Background(), e.env, partRaw(partSlice()))
	if err != nil {
		t.Fatal(err)
	}
	other := []partplan.Slice{{StartBytes: 1 << 20, SizeBytes: 1 << 20, FSType: "ext4"}}
	if _, err := partApplyApply(context.Background(), e.env, partApplyRaw(other, got.(PartitionWritePlan).Token)); code(err) != proto.CodeConflict {
		t.Fatalf("layout swap: %v", err)
	}
	if e.host.ran() != 0 {
		t.Fatal("sfdisk ran")
	}
}

func TestPartitionRefusesAPartitionNodeAndWrongSize(t *testing.T) {
	e := newApplyEnv(t)
	b, _ := json.Marshal(partApplyArgs{ByID: ext4TestByID + "-part1", IdentityKind: "wwn", IdentityValue: ext4TestWWN,
		Confirm: []string{"partition"}, DiskBytes: testDiskBytes, Parts: partSlice()})
	if _, err := partApplyPlan(context.Background(), e.env, b); code(err) != proto.CodeBadRequest {
		t.Fatalf("partition node: %v", err)
	}
	b, _ = json.Marshal(partApplyArgs{ByID: ext4TestByID, IdentityKind: "wwn", IdentityValue: ext4TestWWN,
		Confirm: []string{"partition"}, DiskBytes: testDiskBytes * 2, Parts: partSlice()})
	if _, err := partApplyPlan(context.Background(), e.env, b); code(err) != proto.CodeConflict {
		t.Fatalf("size: %v", err)
	}
}

func TestExt4IdentityAgrees(t *testing.T) {
	ok := []struct{ kind, value, byID string }{
		{"wwn", "naa.5000cca252c8d2a1", "/dev/disk/by-id/wwn-0x5000cca252c8d2a1"},
		{"wwn", "0x5000cca252c8d2a1", "/dev/disk/by-id/wwn-0x5000CCA252C8D2A1-part1"},
		{"wwn", "5000cca252c8d2a1", "/dev/disk/by-id/nvme-eui.5000cca252c8d2a1"},
		{"nvme-uuid", "12345678-1234-1234-1234-123456789abc", "/dev/disk/by-id/nvme-uuid.12345678-1234-1234-1234-123456789ABC"},
		{"serial", "mmvtestdisk01", "/dev/disk/by-id/virtio-mmvtestdisk01"},
		{"serial", "WD-WCAY12345678", "/dev/disk/by-id/ata-VBOX_HARDDISK_WD-WCAY12345678"},
	}
	for _, c := range ok {
		kind, value, err := canonicalExt4Identity(c.kind, c.value, c.byID)
		if err != nil {
			t.Fatal(err)
		}
		if err := ext4IdentityAgrees(kind, value, c.byID); err != nil {
			t.Fatalf("%s %s: %v", c.kind, c.byID, err)
		}
	}
	kind, value, _ := canonicalExt4Identity("wwn", ext4TestWWN, ext4TestByID)
	if err := ext4IdentityAgrees(kind, value, "/dev/disk/by-id/virtio-mmvtestdisk01"); err == nil {
		t.Fatal("virtio path accepted a wwn identity")
	}
	// Codex review of #243, finding 2: a suffix udev never builds is no
	// partition, and the op refuses the path before any identity check.
	for _, p := range []string{ext4TestByID + "-part01", ext4TestByID + "-part0"} {
		if _, _, err := ext4FormatRequest(ext4FormatArgs{ByID: p, IdentityKind: "wwn", IdentityValue: ext4TestWWN, Confirm: []string{"format"}}); code(err) != proto.CodeBadRequest || !strings.Contains(err.Error(), "by_id must be") {
			t.Errorf("%s: %v", p, err)
		}
	}
}

func TestStorageWriteAuditOmitsPath(t *testing.T) {
	if got := ext4FormatAuditArgs(ext4Raw(ext4TestByID, "wwn", ext4TestWWN)); got != "kind=wwn fs=ext4" {
		t.Fatal(got)
	}
	if got := partApplyAuditArgs(partRaw(partSlice())); got != "kind=wwn slices=1" {
		t.Fatal(got)
	}
}

// A pin refusal at apply (another program opened the disk after the review)
// is a journaled failure whose recovery says nothing ran: the generic
// "may be partially formatted" text would be wrong. VM finding 53944d94.
func TestApplyRefusalSaysNothingRan(t *testing.T) {
	e := newApplyEnv(t)
	plan := ext4Plan(t, e)
	e.host.pinErr = errors.New("another program (pid 7 (sleep)) has the disk open; close it and review again. Nothing was written")
	out := ext4Apply(t, e, plan.Token)
	if out.Outcome != OutcomeFailed || !strings.Contains(out.Message, "has the disk open") {
		t.Fatalf("%+v", out)
	}
	if len(out.Recovery) != 1 || out.Recovery[0] != refusedRecovery {
		t.Errorf("recovery %q", out.Recovery)
	}
	if e.host.ran() != 0 {
		t.Error("the format ran")
	}
}

func fsRaw(fs string, token string) json.RawMessage {
	if token == "" {
		b, _ := json.Marshal(ext4FormatArgs{Filesystem: fs, ByID: ext4TestByID, IdentityKind: "wwn", IdentityValue: ext4TestWWN, Confirm: []string{"format"}})
		return b
	}
	b, _ := json.Marshal(ext4FormatApplyArgs{Filesystem: fs, ByID: ext4TestByID, IdentityKind: "wwn", IdentityValue: ext4TestWWN, Confirm: []string{"format"}, Token: token})
	return b
}

// XFS and Btrfs go through the same op: each runs its own tool's one argv
// and the audit names the filesystem.
func TestFormatXFSAndBtrfsThroughTheHelper(t *testing.T) {
	for fs, tool := range map[string]string{"xfs": "mkfs.xfs", "btrfs": "mkfs.btrfs"} {
		e := newApplyEnv(t)
		blank := newMemMounts()
		blank.blank = true
		e.host.MountFS = blank
		got, err := ext4FormatPlan(context.Background(), e.env, fsRaw(fs, ""))
		if err != nil {
			t.Fatalf("%s plan: %v", fs, err)
		}
		p := got.(Ext4FormatPlan)
		if p.Filesystem != fs || !strings.Contains(p.Effect, "as ") || !strings.Contains(strings.Join(p.Consequences, " "), tool) {
			t.Fatalf("%s plan: %+v", fs, p)
		}
		res, err := ext4FormatApply(context.Background(), e.env, fsRaw(fs, p.Token))
		if err != nil || res.(Ext4FormatOutcome).Outcome != OutcomeSucceeded {
			t.Fatalf("%s apply: %v %+v", fs, err, res)
		}
		if e.host.ran() != 1 || strings.Join(e.host.writes[0], " ") != tool+" -q -- "+ext4TestByID {
			t.Fatalf("%s writes %v", fs, e.host.writes)
		}
		if a := ext4FormatAuditArgs(fsRaw(fs, p.Token)); a != "kind=wwn fs="+fs {
			t.Errorf("%s audit %q", fs, a)
		}
	}
}

// A token reviewed for XFS never formats ext4 (or the other way round): the
// helper's digest names the kind, so the apply is refused and nothing runs.
func TestFormatTokenIsBoundToTheFilesystem(t *testing.T) {
	e := newApplyEnv(t)
	blank := newMemMounts()
	blank.blank = true
	e.host.MountFS = blank
	got, err := ext4FormatPlan(context.Background(), e.env, fsRaw("xfs", ""))
	if err != nil {
		t.Fatal(err)
	}
	tok := got.(Ext4FormatPlan).Token
	if res, err := ext4FormatApply(context.Background(), e.env, fsRaw("ext4", tok)); err == nil && res.(Ext4FormatOutcome).Outcome == OutcomeSucceeded {
		t.Fatalf("an XFS token formatted ext4: %+v", res)
	}
	if e.host.ran() != 0 {
		t.Fatalf("mkfs ran: %v", e.host.writes)
	}
}

func TestFormatRefusesAnUnknownFilesystem(t *testing.T) {
	e := newApplyEnv(t)
	for _, fs := range []string{"vfat", "EXT4", "ext4 ", "ntfs"} {
		if _, err := ext4FormatPlan(context.Background(), e.env, fsRaw(fs, "")); code(err) != proto.CodeBadRequest {
			t.Errorf("%q: %v", fs, err)
		}
	}
	if ext4FormatAuditArgs(fsRaw("vfat", "t")) != "invalid args" {
		t.Error("audit accepted an unknown filesystem")
	}
}

// Codex review of #239 round 3, finding 5: the broker waits for the tool's
// own timeout, the whole open-file check and a minute for reviews, read-back
// and the answer, so a slow check never turns a finished write into a lost
// answer.
func TestStorageWriteBudgetsCoverThePin(t *testing.T) {
	for _, c := range []struct {
		w    storageWrite
		tool time.Duration
	}{{ext4Write, storageapply.MkfsTimeout}, {partWrite, storageapply.PartitionTimeout + storageapply.ReadBackTimeout}} {
		if c.w.budget < c.tool+storageapply.PinBudget()+time.Minute {
			t.Errorf("%s: budget %v < tool %v + pin %v + 1m", c.w.op, c.w.budget, c.tool, storageapply.PinBudget())
		}
	}
}
