// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package storageapply

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"homelab-control/backend/internal/partplan"
	"homelab-control/backend/internal/storagecap"
)

const (
	testByID = "/dev/disk/by-id/wwn-0x5000cca252c8d2a1"
	testWWN  = "naa.5000cca252c8d2a1"
	diskSize = 8 << 20
)

// FakeHost is a Host for tests. Facts returns the device state for the n-th
// Inspect call (1-based).
func (h *FakeHost) DevExists(name string) (bool, error) { return name == "null", nil }

type FakeHost struct {
	NoMountFS
	// SBs are the superblocks Superblock serves, by offset (zeros elsewhere).
	SBs      map[int64][]byte
	mu       sync.Mutex
	Facts    func(n int) DeviceFact
	inspects int
	Missing  bool
	Exit     int
	RunErr   error
	ReadBack func() (int, []byte, error)
	// PinErr refuses the pin; Pins counts pins and Unpinned the closed ones.
	PinErr error
	Pins   int
	// PinArgs is each pin's by-id path, device number and related devices.
	PinArgs [][]string
	Devs    []*os.File
	Runs    [][]string
	Stdins  [][]byte
	// RunDevs is the device each run was given; OpenAtRun says it was open.
	RunDevs   []*os.File
	OpenAtRun []bool
	// Entered is closed when the first write starts; the write then waits
	// for Release.
	Entered, Release chan struct{}
}

func ready() DeviceFact {
	return DeviceFact{BlockDevice: true, Rdev: "254:0", Identities: []string{identityKey("wwn", testWWN)}}
}

func (h *FakeHost) Inspect(string) (DeviceFact, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.inspects++
	if h.Facts == nil {
		return ready(), nil
	}
	return h.Facts(h.inspects), nil
}

func (h *FakeHost) Geometry(string) (uint64, uint64, error) { return 512, diskSize, nil }

func (h *FakeHost) Pin(byID, rdev string, related []string) (*os.File, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.Pins++
	h.PinArgs = append(h.PinArgs, append([]string{byID, rdev}, related...))
	if h.PinErr != nil {
		return nil, h.PinErr
	}
	f, err := os.Open(os.DevNull)
	h.Devs = append(h.Devs, f)
	return f, err
}

func (h *FakeHost) Tooling(kind string) storagecap.Tooling {
	id, pkg := kind, "x"
	if MountKind(kind) {
		id = "systemctl"
	}
	if t := MkfsTool(kind); t != "" {
		id, pkg = t, "pkg-of-"+t
	}
	return storagecap.Tooling{Family: "debian", Required: []storagecap.ToolItem{{ID: id, Package: pkg, Installed: !h.Missing}}}
}

func (h *FakeHost) Run(_ context.Context, argv []string, stdin []byte, _ time.Duration, dev *os.File) (int, []byte, error) {
	if !ValidArgv(argv) {
		panic("argv outside the grammar: " + strings.Join(argv, " "))
	}
	h.mu.Lock()
	_, statErr := dev.Stat()
	h.RunDevs, h.OpenAtRun = append(h.RunDevs, dev), append(h.OpenAtRun, dev != nil && statErr == nil)
	h.Runs = append(h.Runs, argv)
	h.Stdins = append(h.Stdins, stdin)
	first := len(h.Runs) == 1
	h.mu.Unlock()
	if argv[1] == "--json" {
		if h.ReadBack != nil {
			return h.ReadBack()
		}
		return 0, SfdiskJSON(partSlice()), nil
	}
	if first && h.Entered != nil {
		close(h.Entered)
		<-h.Release
	}
	return h.Exit, nil, h.RunErr
}

func (h *FakeHost) writes() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, r := range h.Runs {
		if r[1] != "--json" {
			n++
		}
	}
	return n
}

func partSlice() []partplan.Slice {
	return []partplan.Slice{{StartBytes: 1 << 20, SizeBytes: 2 << 20, FSType: "ext4"}}
}

// SfdiskJSON is `sfdisk --json` output for the table GPTScript writes.
func SfdiskJSON(parts []partplan.Slice) []byte {
	rows, err := partplan.GPTRows(partplan.Request{DiskBytes: diskSize, Parts: parts}, 512)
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

func dev() Device { return Device{ByID: testByID, IdentityKind: "wwn", IdentityValue: testWWN} }

func mkfsReq() Request {
	return Request{Version: ProtocolVersion, Mode: ModeReview, Kind: KindMkfsExt4, Device: dev()}
}

func gptReq() Request {
	return Request{Version: ProtocolVersion, Mode: ModeReview, Kind: KindPartitionGPT, Device: dev(),
		Partition: &Partition{DiskBytes: diskSize, Parts: partSlice()}}
}

func reviewThenApply(t *testing.T, h Host, req Request) Result {
	t.Helper()
	r := Review(h, req)
	if r.Refused != "" || r.Digest == "" {
		t.Fatalf("review: %+v", r)
	}
	req.Mode, req.Digest = ModeApply, r.Digest
	return Apply(context.Background(), h, req)
}

// Codex review of #243, finding 2: only canonical partition suffixes are
// valid by-id paths.
func TestValidByIDPartitionSuffix(t *testing.T) {
	for _, p := range []string{testByID + "-part1", testByID + "-part12", testByID + "-part999", "/dev/disk/by-id/virtio-HCTESTA01-part3"} {
		if !ValidByID(p) {
			t.Errorf("refused %s", p)
		}
	}
	for _, p := range []string{testByID + "-part0", testByID + "-part01", testByID + "-part1000", "/dev/disk/by-id/virtio-HCTESTA01-part01", "/dev/disk/by-id/ata-DISK-part007"} {
		if ValidByID(p) {
			t.Errorf("accepted %s", p)
		}
	}
}

func TestValidArgv(t *testing.T) {
	ok := [][]string{
		{"sfdisk", "--wipe=always", "--wipe-partitions=always", "--", testByID},
		{"sfdisk", "--json", "--", testByID},
		{"mkfs.ext4", "-q", "--", testByID},
		{"mkfs.ext4", "-q", "--", testByID + "-part1"},
		{"mkfs.ext4", "-q", "--", "/dev/disk/by-id/virtio-mmvtestdisk01"},
		{"mkfs.xfs", "-q", "--", testByID},
		{"mkfs.btrfs", "-q", "--", testByID + "-part1"},
	}
	for _, a := range ok {
		if !ValidArgv(a) {
			t.Errorf("refused %v", a)
		}
	}
	bad := [][]string{
		{"sfdisk", "--wipe=always", "--wipe-partitions=always", "--", testByID + "-part1"},
		{"sfdisk", "--force", "--", testByID},
		{"sfdisk", "--json", "--", "/dev/sda"},
		{"mkfs.ext4", "-F", "--", testByID},
		{"mkfs.ext4", "-q", "--", "/dev/vda"},
		{"mkfs.ext4", "-q", "--", "/dev/disk/by-id/../../vda"},
		{"mkfs.ext4", "-q", "--", "/dev/disk/by-path/pci-0000:00:1f.2-ata-1"},
		{"mkfs.ext4", "-q", "--", "/dev/disk/by-id/dm-name-vg-lv"},
		{"mkfs.ext4", "-q", "--", testByID, testByID},
		{"mkfs.vfat", "-q", "--", testByID},
		{"mkfs.xfs", "-f", "--", testByID},
		{"mkfs.btrfs", "-q", "-f", "--", testByID},
		{"mkfs.xfs", "-q", "--", "/dev/vda"},
		{"wipefs", "-a", testByID},
		{"sh", "-c", "true"},
		{},
	}
	for _, a := range bad {
		if ValidArgv(a) {
			t.Errorf("accepted %v", a)
		}
	}
	if ReadsStdin([]string{"sfdisk", "--json", "--", testByID}) || !ReadsStdin(gptArgv(testByID)) {
		t.Error("stdin rule")
	}
}

func TestMkfsReviewApply(t *testing.T) {
	h := &FakeHost{}
	out := reviewThenApply(t, h, mkfsReq())
	if out.Outcome != OutcomeSucceeded || out.ExitCode == nil || *out.ExitCode != 0 || len(h.Runs) != 1 {
		t.Fatalf("%+v runs %v", out, h.Runs)
	}
	if strings.Join(h.Runs[0], " ") != "mkfs.ext4 -q -- "+testByID || len(h.Stdins[0]) != 0 {
		t.Fatalf("argv %v stdin %q", h.Runs[0], h.Stdins[0])
	}
}

func TestGPTReviewApplyReadsBack(t *testing.T) {
	h := &FakeHost{}
	out := reviewThenApply(t, h, gptReq())
	if out.Outcome != OutcomeSucceeded || out.Partitions != 1 || !strings.Contains(out.Message, "reads back the planned table (1 partitions)") {
		t.Fatalf("%+v", out)
	}
	if len(h.Runs) != 2 || strings.Join(h.Runs[1], " ") != "sfdisk --json -- "+testByID || !strings.Contains(string(h.Stdins[0]), "label: gpt") {
		t.Fatalf("runs %v stdin %q", h.Runs, h.Stdins)
	}
}

func TestGPTReadBackMismatchOrFailureIsUncertain(t *testing.T) {
	other := []partplan.Slice{{StartBytes: 1 << 20, SizeBytes: 1 << 20, FSType: "ext4"}}
	for name, rb := range map[string]func() (int, []byte, error){
		"different table": func() (int, []byte, error) { return 0, SfdiskJSON(other), nil },
		"non-zero":        func() (int, []byte, error) { return 1, nil, nil },
		"no run":          func() (int, []byte, error) { return -1, nil, ErrTimeout },
	} {
		h := &FakeHost{ReadBack: rb}
		out := reviewThenApply(t, h, gptReq())
		if out.Outcome != OutcomeUncertain || !strings.Contains(out.Message, "could not be confirmed") {
			t.Errorf("%s: %+v", name, out)
		}
	}
}

func TestCommandFailuresAreUncertainAndNotRetried(t *testing.T) {
	for name, h := range map[string]*FakeHost{
		"non-zero": {Exit: 1},
		"timeout":  {RunErr: ErrTimeout},
		"no start": {RunErr: os.ErrNotExist},
		"gone":     {Facts: func(n int) DeviceFact { return map[bool]DeviceFact{true: ready()}[n <= 3] }},
		"mounted": {Facts: func(n int) DeviceFact {
			return map[bool]DeviceFact{true: ready(), false: {BlockDevice: true, Mounted: true, Rdev: "254:0"}}[n <= 3]
		}},
	} {
		out := reviewThenApply(t, h, mkfsReq())
		if out.Outcome != OutcomeUncertain || h.writes() != 1 {
			t.Errorf("%s: %+v runs %d", name, out, h.writes())
		}
	}
}

func TestReviewRefusesIneligibleDisks(t *testing.T) {
	for name, f := range map[string]DeviceFact{
		"not a block device": {},
		"mounted":            {BlockDevice: true, Mounted: true, Rdev: "254:0"},
		"holders":            {BlockDevice: true, HasHolders: true, Rdev: "254:0"},
		"pool member":        {BlockDevice: true, Member: "ZFS pool", Rdev: "254:0"},
	} {
		h := &FakeHost{Facts: func(int) DeviceFact { return f }}
		if r := Review(h, mkfsReq()); r.Code != CodePolicy || r.Digest != "" {
			t.Errorf("%s: %+v", name, r)
		}
	}
	if r := Review(&FakeHost{Missing: true}, mkfsReq()); r.Code != CodeUnavailable || r.Digest != "" {
		t.Errorf("tool missing: %+v", r)
	}
	member := &FakeHost{Facts: func(int) DeviceFact {
		return DeviceFact{BlockDevice: true, Member: "LVM physical volume", Rdev: "254:0"}
	}}
	if r := Review(member, gptReq()); r.Code != CodePolicy || !strings.Contains(r.Refused, "storage label (LVM physical volume)") || member.writes() != 0 {
		t.Errorf("GPT over a volume group member: %+v", r)
	}
	req := gptReq()
	req.Partition.DiskBytes = diskSize * 2
	if r := Review(&FakeHost{}, req); r.Code != CodeConflict {
		t.Errorf("size mismatch: %+v", r)
	}
	req = gptReq()
	req.Device.ByID += "-part1"
	if r := Review(&FakeHost{}, req); r.Code != CodeBadRequest {
		t.Errorf("GPT on a partition: %+v", r)
	}
	req = mkfsReq()
	req.Device.IdentityKind = "kernel"
	if r := Review(&FakeHost{}, req); r.Code != CodeBadRequest {
		t.Errorf("weak identity: %+v", r)
	}
	req = mkfsReq()
	req.Kind = "fs.mkfs.vfat"
	if r := Review(&FakeHost{}, req); r.Code != CodeBadRequest {
		t.Errorf("unknown kind: %+v", r)
	}
}

func TestApplyRunsNothingWhenTheDiskChanged(t *testing.T) {
	// Mounted between review and apply.
	h := &FakeHost{Facts: func(n int) DeviceFact {
		if n == 1 {
			return ready()
		}
		return DeviceFact{BlockDevice: true, Mounted: true, Rdev: "254:0"}
	}}
	if out := reviewThenApply(t, h, mkfsReq()); out.Refused == "" || out.Code != CodePolicy || len(h.Runs) != 0 {
		t.Fatalf("%+v", out)
	}
	// A different device number (another disk took the name).
	h = &FakeHost{Facts: func(n int) DeviceFact {
		if n == 1 {
			return ready()
		}
		f := ready()
		f.Rdev = "254:16"
		return f
	}}
	if out := reviewThenApply(t, h, mkfsReq()); out.Code != CodeConflict || len(h.Runs) != 0 ||
		strings.Contains(out.Refused, "fstab") || strings.Contains(out.Refused, "layout") {
		t.Fatalf("%+v", out)
	}
	// A different layout than reviewed.
	h = &FakeHost{}
	r := Review(h, gptReq())
	req := gptReq()
	req.Partition.Parts = []partplan.Slice{{StartBytes: 1 << 20, SizeBytes: 1 << 20, FSType: "ext4"}}
	req.Mode, req.Digest = ModeApply, r.Digest
	if out := Apply(context.Background(), h, req); out.Code != CodeConflict || len(h.Runs) != 0 || strings.Contains(out.Refused, "fstab") {
		t.Fatalf("%+v", out)
	}
	// No digest.
	if out := Apply(context.Background(), h, Request{Version: ProtocolVersion, Mode: ModeApply, Kind: KindMkfsExt4, Device: dev()}); out.Code != CodeBadRequest {
		t.Fatalf("%+v", out)
	}
}

func TestHandleRunsOneWriteAtATime(t *testing.T) {
	lock := filepath.Join(t.TempDir(), "write.lock")
	h := &FakeHost{Entered: make(chan struct{}), Release: make(chan struct{})}
	r := Review(h, mkfsReq())
	req := mkfsReq()
	req.Mode, req.Digest = ModeApply, r.Digest
	done := make(chan Result, 1)
	go func() { done <- Handle(context.Background(), h, req, lock) }()
	<-h.Entered
	// The same disk under another alias, or any other disk: refused.
	second := Handle(context.Background(), h, req, lock)
	close(h.Release)
	first := <-done
	if first.Outcome != OutcomeSucceeded || second.Code != CodeConflict || second.Refused == "" || h.writes() != 1 {
		t.Fatalf("first %+v second %+v writes %d", first, second, h.writes())
	}
	// Review does not take the lock.
	if r := Handle(context.Background(), h, mkfsReq(), lock); r.Digest == "" {
		t.Fatalf("%+v", r)
	}
	if r := Handle(context.Background(), h, Request{Version: ProtocolVersion, Mode: "run"}, lock); r.Code != CodeBadRequest {
		t.Fatalf("%+v", r)
	}
}

// Device fixtures (moved from the broker's ext4 inspector).

func writeFile(t *testing.T, p, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestPartitionSymlinkIsBusy(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "sys/class/block/vda1/dev"), "8:1\n")
	block := filepath.Join(root, "sys/block/vda")
	writeFile(t, filepath.Join(block, "dev"), "8:0\n")
	if err := os.Symlink("../../class/block/vda1", filepath.Join(block, "vda1")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(block, "vda2/dev"), "8:2\n")
	d := Disks{Root: root}
	parts, _, err := d.partitions("vda")
	if err != nil {
		t.Fatal(err)
	}
	if !parts["8:1"] || !parts["8:2"] || parts["8:0"] {
		t.Fatalf("%#v", parts)
	}
	if !mountBusy("36 35 8:1 / /mnt rw - ext4 /dev/vda1 rw\n", "8:0", parts, nil) {
		t.Fatal("mounted symlink partition not busy")
	}
	if busy, err := d.swapBusy("Filename Type\n8:2 partition\n", "8:0", parts); err != nil || !busy {
		t.Fatalf("swap partition busy %v err %v", busy, err)
	}
}

func TestMountBusy(t *testing.T) {
	parts := map[string]bool{"254:1": true}
	if !mountBusy("36 35 254:0 / /mnt rw - ext4 /dev/vda rw\n", "254:0", nil, nil) ||
		!mountBusy("36 35 254:1 / /mnt rw - ext4 /dev/vda1 rw\n", "254:0", parts, nil) ||
		mountBusy("36 35 8:0 / / rw - ext4 /dev/sda rw\n", "254:0", parts, nil) {
		t.Fatal("mountBusy")
	}
}

func TestLinuxRdevMatchesDevNull(t *testing.T) {
	fi, err := os.Stat("/dev/null")
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := linuxRdev(fi); !ok || got != "1:3" {
		t.Fatalf("rdev %q ok %v", got, ok)
	}
}

func TestInspectRefusesARegularFileAndKernelNodes(t *testing.T) {
	root := t.TempDir()
	byID := "/dev/disk/by-id/virtio-mmvtestdisk01"
	writeFile(t, filepath.Join(root, "dev/vda"), "not a disk")
	if err := os.MkdirAll(filepath.Join(root, "dev/disk/by-id"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../vda", filepath.Join(root, byID)); err != nil {
		t.Fatal(err)
	}
	d := Disks{Root: root}
	fact, err := d.Inspect(byID)
	if err != nil || fact.BlockDevice {
		t.Fatalf("%+v %v", fact, err)
	}
	for _, node := range []string{"dm-0", "md127", "loop0", "zd0"} {
		writeFile(t, filepath.Join(root, "dev", node), "x")
		link := filepath.Join(root, "dev/disk/by-id/virtio-"+node)
		if err := os.Symlink("../../"+node, link); err != nil {
			t.Fatal(err)
		}
		if _, err := d.Inspect("/dev/disk/by-id/virtio-" + node); RefusalCode(err) != CodePolicy {
			t.Errorf("%s: %v", node, err)
		}
	}
	if _, err := d.Inspect("/dev/disk/by-id/virtio-absent"); err == nil || RefusalCode(err) != CodeUnavailable {
		t.Errorf("absent: %v", err)
	}
}

// A partition has no /sys/block/<name>; its busy check must still work, so a
// partition can be formatted (the broker inspector refused every partition).
func TestPartitionTargetBusyCheck(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "sys/class/block/vda1/partition"), "1\n")
	d := Disks{Root: root}
	parts, _, err := d.partitions("vda1")
	if err != nil || len(parts) != 0 {
		t.Fatalf("%v %v", parts, err)
	}
	if _, _, err := d.partitions("vdz"); err == nil || RefusalCode(err) != CodeUnavailable {
		t.Fatalf("unknown disk: %v", err)
	}
}

func TestGeometry(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "sys/dev/block/254:0/queue/logical_block_size"), "4096\n")
	writeFile(t, filepath.Join(root, "sys/dev/block/254:0/size"), "16384\n")
	d := Disks{Root: root}
	sector, size, err := d.Geometry("254:0")
	if err != nil || sector != 4096 || size != 16384*512 {
		t.Fatalf("%d %d %v", sector, size, err)
	}
	if _, _, err := d.Geometry("../x"); RefusalCode(err) != CodePolicy {
		t.Fatal(err)
	}
	if _, _, err := d.Geometry("254:1"); err == nil || RefusalCode(err) != CodeUnavailable {
		t.Fatal(err)
	}
}

// A partition that is an LVM physical volume or md member has its holder
// under its own sysfs entry, not the disk's.
func TestPartitionHoldersMakeTheDiskBusy(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "proc/self/mountinfo"), "")
	writeFile(t, filepath.Join(root, "proc/swaps"), "Filename Type\n")
	writeFile(t, filepath.Join(root, "sys/block/vda/vda1/dev"), "8:1\n")
	// As on sysfs: a disk has holders and slaves, a partition only holders.
	for _, p := range []string{"8:0/holders", "8:0/slaves", "8:1/holders"} {
		if err := os.MkdirAll(filepath.Join(root, "sys/dev/block", p), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	d := Disks{Root: root}
	parts, _, err := d.partitions("vda")
	if err != nil {
		t.Fatal(err)
	}
	if _, holders, err := d.busy("8:0", parts); err != nil || holders {
		t.Fatalf("idle disk: holders %v err %v", holders, err)
	}
	writeFile(t, filepath.Join(root, "sys/dev/block/8:1/holders/dm-0"), "")
	if _, holders, err := d.busy("8:0", parts); err != nil || !holders {
		t.Fatalf("partition holder not seen: holders %v err %v", holders, err)
	}
}

func TestMemberLabel(t *testing.T) {
	const size = 64 << 20
	put := func(off int64, b []byte) []byte {
		img := make([]byte, size)
		copy(img[off:], b)
		return img
	}
	le := func(v uint32) []byte { b := make([]byte, 4); binary.LittleEndian.PutUint32(b, v); return b }
	lvm := append(append([]byte("LABELONE"), make([]byte, 16)...), []byte("LVM2 001")...)
	for name, c := range map[string]struct {
		img  []byte
		want string
	}{
		"blank":             {make([]byte, size), ""},
		"zfs label 0":       {put(zfsNVOffset+100, []byte("pool_guid")), "ZFS pool"},
		"zfs label 1":       {put(zfsLabelSize+zfsNVOffset+9, []byte("pool_guid")), "ZFS pool"},
		"zfs label 3 only":  {put(size-zfsLabelSize+zfsNVOffset+77, []byte("pool_guid")), "ZFS pool"},
		"zfs hot spare":     {put(zfsNVOffset+40, []byte("is_spare")), "ZFS pool"},
		"zfs l2arc":         {put(zfsLabelSize+zfsNVOffset+40, []byte("is_l2cache")), "ZFS pool"},
		"lvm sector 1":      {put(512, lvm), "LVM physical volume"},
		"md 1.2":            {put(4096, le(mdMagic)), "md array"},
		"md 1.0":            {put(((size/512-16)&^7)*512, le(mdMagic)), "md array"},
		"md 0.90":           {put(size-64<<10, le(mdMagic)), "md array"},
		"btrfs two devices": {btrfsDevices(put(64<<10+64, []byte("_BHRfS_M")), 2), "multi-device Btrfs"},
		"btrfs no count":    {put(64<<10+64, []byte("_BHRfS_M")), "multi-device Btrfs"},
		"btrfs one device":  {btrfsDevices(put(64<<10+64, []byte("_BHRfS_M")), 1), ""},
		"ext4 is not one":   {put(1024+0x38, []byte{0x53, 0xef}), ""},
		"name outside nv":   {put(zfsLabelSize-8, []byte("pool_guid")), ""},
	} {
		got, err := memberLabel(bytes.NewReader(c.img), size)
		if err != nil || got != c.want {
			t.Errorf("%s: %q %v", name, got, err)
		}
	}
	// A device too small for any label offset is read without error.
	if got, err := memberLabel(bytes.NewReader(make([]byte, 1000)), 1000); err != nil || got != "" {
		t.Errorf("tiny: %q %v", got, err)
	}
	// A read error fails closed.
	if _, err := memberLabel(failingReader{}, size); err == nil {
		t.Error("read error ignored")
	}
}

type failingReader struct{}

func (failingReader) ReadAt([]byte, int64) (int, error) { return 0, errors.New("EIO") }

func TestMemberReadsTheNodeReadOnly(t *testing.T) {
	root := t.TempDir()
	img := make([]byte, 4<<20)
	copy(img[512:], append(append([]byte("LABELONE"), make([]byte, 16)...), []byte("LVM2 001")...))
	writeFile(t, filepath.Join(root, "dev/vda1"), string(img))
	if err := os.Chmod(filepath.Join(root, "dev/vda1"), 0o444); err != nil {
		t.Fatal(err)
	}
	d := Disks{Root: root}
	if m, err := d.member("/dev/vda1"); err != nil || m != "LVM physical volume" {
		t.Fatalf("%q %v", m, err)
	}
	if _, err := d.member("/dev/vdz"); err == nil || RefusalCode(err) != CodeUnavailable {
		t.Fatalf("missing node: %v", err)
	}
}

// A partition inherits its disk's holders, mounts and labels (review finding:
// a whole-disk md member with end metadata, or a disk held by multipath, still
// shows partitions that have none of their own). Siblings do not count.
func TestPartitionParentDisk(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "proc/self/mountinfo"), "36 35 8:2 / /srv rw - ext4 /dev/vda2 rw\n")
	writeFile(t, filepath.Join(root, "proc/swaps"), "Filename Type\n")
	disk := filepath.Join(root, "sys/devices/virtual/block/vda")
	writeFile(t, filepath.Join(disk, "dev"), "8:0\n")
	for i, p := range []string{"vda1", "vda2"} {
		writeFile(t, filepath.Join(disk, p, "dev"), fmt.Sprintf("8:%d\n", i+1))
		writeFile(t, filepath.Join(disk, p, "partition"), fmt.Sprintf("%d\n", i+1))
		writeFile(t, filepath.Join(disk, p, "start"), "2048\n")
		writeFile(t, filepath.Join(disk, p, "size"), "1048576\n")
	}
	for _, n := range []string{"vda", "vda1", "vda2"} {
		if err := os.MkdirAll(filepath.Join(root, "sys/class/block"), 0o755); err != nil {
			t.Fatal(err)
		}
		target := "../../devices/virtual/block/vda"
		if n != "vda" {
			target += "/" + n
		}
		if err := os.Symlink(target, filepath.Join(root, "sys/class/block", n)); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{"8:0/holders", "8:0/slaves", "8:1/holders", "8:2/holders"} {
		if err := os.MkdirAll(filepath.Join(root, "sys/dev/block", p), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	d := Disks{Root: root}
	parent, ok, err := d.parentDisk("vda1")
	if err != nil || !ok || parent != "vda" {
		t.Fatalf("parent %q %v %v", parent, ok, err)
	}
	if _, ok, err := d.parentDisk("vda"); ok || err != nil {
		t.Fatalf("whole disk has a parent: %v %v", ok, err)
	}
	if e, err := d.extent("vda1"); err != nil || e != "2048 1048576" {
		t.Fatalf("extent %q %v", e, err)
	}
	// A mounted sibling (vda2) does not make vda1's parent busy.
	if m, h, err := d.busy("8:0", nil); err != nil || m || h {
		t.Fatalf("parent busy %v %v %v", m, h, err)
	}
	writeFile(t, filepath.Join(root, "sys/dev/block/8:0/holders/md0"), "")
	if _, h, err := d.busy("8:0", nil); err != nil || !h {
		t.Fatalf("parent holder not seen: %v %v", h, err)
	}
	// A broken class link fails closed.
	if err := os.Remove(filepath.Join(root, "sys/class/block/vda1")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "sys/class/block/vda1"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(root, "sys/class/block/vda1/partition"), "1\n")
	if _, _, err := d.parentDisk("vda1"); err == nil || RefusalCode(err) != CodeUnavailable {
		t.Fatalf("unlinked partition: %v", err)
	}
}

// The format digest binds the partition's extent: a table rewritten between
// plan and apply keeps the rdev but moves the partition.
func TestMkfsDigestBindsPartitionExtent(t *testing.T) {
	extent := "2048 1048576"
	h := &FakeHost{Facts: func(int) DeviceFact {
		f := ready()
		f.Rdev, f.Extent = "254:1", extent
		return f
	}}
	req := mkfsReq()
	r := Review(h, req)
	if r.Digest == "" {
		t.Fatalf("%+v", r)
	}
	extent = "4096 1048576"
	req.Mode, req.Digest = ModeApply, r.Digest
	if a := Apply(context.Background(), h, req); a.Code != CodeConflict || h.writes() != 0 {
		t.Fatalf("moved partition: %+v writes %d", a, h.writes())
	}
}

// A missing holders directory still fails closed.
func TestHoldersDirectoryRequired(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "sys/dev/block/8:1/slaves"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := (Disks{Root: root}).hasHolders("8:1"); err == nil || RefusalCode(err) != CodeUnavailable {
		t.Fatalf("missing holders: %v", err)
	}
}

// partitionTree is the TestPartitionParentDisk sysfs tree: disk vda (8:0)
// with vda1 and vda2, and vda's serial; vdb carries the same serial when
// clone is set.
func partitionTree(t *testing.T, clone bool) string {
	t.Helper()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "proc/self/mountinfo"), "")
	writeFile(t, filepath.Join(root, "proc/swaps"), "Filename Type\n")
	disk := filepath.Join(root, "sys/devices/virtual/block/vda")
	writeFile(t, filepath.Join(disk, "dev"), "8:0\n")
	for i, p := range []string{"vda1", "vda2"} {
		writeFile(t, filepath.Join(disk, p, "dev"), fmt.Sprintf("8:%d\n", i+1))
		writeFile(t, filepath.Join(disk, p, "partition"), fmt.Sprintf("%d\n", i+1))
		writeFile(t, filepath.Join(disk, p, "start"), fmt.Sprintf("%d\n", 2048+i*1048576))
		writeFile(t, filepath.Join(disk, p, "size"), "1048576\n")
	}
	if err := os.MkdirAll(filepath.Join(root, "sys/class/block"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"vda", "vda1", "vda2"} {
		target := "../../devices/virtual/block/vda"
		if n != "vda" {
			target += "/" + n
		}
		if err := os.Symlink(target, filepath.Join(root, "sys/class/block", n)); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{"8:0/holders", "8:0/slaves", "8:1/holders", "8:2/holders"} {
		if err := os.MkdirAll(filepath.Join(root, "sys/dev/block", p), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range []string{"vda", "vda1", "vda2"} {
		if err := os.MkdirAll(filepath.Join(root, "dev"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "dev", n), make([]byte, 1<<20), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, filepath.Join(root, "sys/block/vda/serial"), "HCTESTA01")
	if clone {
		writeFile(t, filepath.Join(root, "sys/block/vdb/serial"), "HCTESTA01")
	}
	return root
}

// Codex review of #237, finding 1: a by-id name that says partition N must
// resolve to partition N, and a whole-disk name to a whole disk.
func TestInspectRefusesAPartitionNameThatResolvesElsewhere(t *testing.T) {
	d := Disks{Root: partitionTree(t, false)}
	const base = "/dev/disk/by-id/virtio-HCTESTA01"
	for _, c := range []struct{ byID, name, rdev string }{
		{base + "-part1", "vda2", "8:2"}, // stale -part1 link to partition 2
		{base + "-part1", "vda", "8:0"},  // partition name, whole disk
		{base, "vda1", "8:1"},            // whole-disk name, partition
		// Codex review of #243, finding 2: suffixes udev never builds.
		{base + "-part01", "vda", "8:0"},
		{base + "-part0", "vda", "8:0"},
		{base + "-part01", "vda1", "8:1"},
	} {
		if _, err := d.inspectNode(c.byID, c.name, c.rdev); RefusalCode(err) != CodeConflict || !strings.Contains(err.Error(), "nothing was written") {
			t.Errorf("%s -> %s: %v", c.byID, c.name, err)
		}
	}
	for _, c := range []struct{ byID, name, rdev string }{
		{base + "-part2", "vda2", "8:2"},
		{base, "vda", "8:0"},
	} {
		if _, err := d.inspectNode(c.byID, c.name, c.rdev); err != nil {
			t.Errorf("%s -> %s refused: %v", c.byID, c.name, err)
		}
	}
}

// Codex review of #237, finding 6: inspecting a partition reads its disk's
// identity, and sees a clone of it on another disk, through the real
// inspection path.
func TestInspectReadsTheParentIdentityOfAPartition(t *testing.T) {
	const byID = "/dev/disk/by-id/virtio-HCTESTA01-part1"
	fact, err := Disks{Root: partitionTree(t, false)}.inspectNode(byID, "vda1", "8:1")
	if err != nil || !slices.Equal(fact.Identities, []string{"serial:HCTESTA01"}) || fact.Extent != "2048 1048576" {
		t.Fatalf("%+v %v", fact, err)
	}
	fact, err = Disks{Root: partitionTree(t, true)}.inspectNode(byID, "vda1", "8:1")
	if err != nil || fact.Shared["serial:HCTESTA01"] != "vdb" {
		t.Fatalf("clone not seen: %+v %v", fact, err)
	}
}

// Each format kind plans exactly its own tool's one argv form, on the pinned
// path, with the format confirmation.
func TestReviewPlansEachFormatKind(t *testing.T) {
	for kind, tool := range map[string]string{KindMkfsExt4: "mkfs.ext4", KindMkfsXFS: "mkfs.xfs", KindMkfsBtrfs: "mkfs.btrfs"} {
		req := mkfsReq()
		req.Kind = kind
		p, err := review(&FakeHost{}, req)
		if err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		if want := []string{tool, "-q", "--", req.Device.ByID}; !slices.Equal(p.argv, want) || p.tool != tool {
			t.Errorf("%s: argv %q tool %q", kind, p.argv, p.tool)
		}
		if MkfsTool(kind) != tool {
			t.Errorf("MkfsTool(%s) = %q", kind, MkfsTool(kind))
		}
	}
	if MkfsTool(KindMountExt4) != "" || MkfsTool(KindLVMRAIDCreate) != "" {
		t.Error("MkfsTool names a tool for a kind that formats nothing")
	}
}

// Superblock serves SBs by offset and zeros elsewhere (a blank disk).
func (h *FakeHost) Superblock(_ string, off int64) ([]byte, error) {
	if b, ok := h.SBs[off]; ok {
		return b, nil
	}
	return make([]byte, superblockSize), nil
}

// XFS and Btrfs formats are refused at review on a disk that holds any
// filesystem these tools would refuse to overwrite; nothing runs.
func TestXFSAndBtrfsRefuseAnExistingFilesystem(t *testing.T) {
	existing := map[string]map[int64][]byte{
		"ext4":  {superblockOffset: superblock(ext4Magic, fsTestUUID)},
		"xfs":   {xfsSuperblockOffset: xfsSuperblock(fsTestUUID)},
		"btrfs": {btrfsSuperblockOffset: btrfsSuperblock(fsTestUUID)},
	}
	for _, kind := range []string{KindMkfsXFS, KindMkfsBtrfs} {
		for fs, sbs := range existing {
			h := &FakeHost{SBs: sbs}
			req := mkfsReq()
			req.Kind = kind
			if r := Review(h, req); r.Code != CodePolicy || !strings.Contains(r.Refused, "holds a "+fs+" filesystem") || !strings.Contains(r.Refused, MkfsTool(kind)) {
				t.Errorf("%s over %s: %+v", kind, fs, r)
			}
		}
	}
	// ext4 keeps overwriting, as reviewed before (the page warns).
	h := &FakeHost{SBs: map[int64][]byte{xfsSuperblockOffset: xfsSuperblock(fsTestUUID)}}
	if r := Review(h, mkfsReq()); r.Refused != "" {
		t.Errorf("ext4 over xfs: %+v", r)
	}
}

// pinHook runs onPin after the pin, before the review held under it.
type pinHook struct {
	*FakeHost
	onPin func()
}

func (h pinHook) Pin(byID, rdev string, related []string) (*os.File, error) {
	f, err := h.FakeHost.Pin(byID, rdev, related)
	if err == nil && h.onPin != nil {
		h.onPin()
	}
	return f, err
}

// Codex review of #242, finding 4: the check holds at apply. A blank disk is
// reviewed (a real digest); a filesystem then appears before the apply, or
// while the disk is pinned. The apply is refused and nothing runs.
func TestXFSAndBtrfsApplyRefusesAFilesystemThatAppeared(t *testing.T) {
	existing := map[string]map[int64][]byte{
		"ext4":  {superblockOffset: superblock(ext4Magic, fsTestUUID)},
		"xfs":   {xfsSuperblockOffset: xfsSuperblock(fsTestUUID)},
		"btrfs": {btrfsSuperblockOffset: btrfsSuperblock(fsTestUUID)},
	}
	for _, kind := range []string{KindMkfsXFS, KindMkfsBtrfs} {
		for fs, sbs := range existing {
			for _, when := range []string{"before apply", "under the pin"} {
				fh := &FakeHost{}
				h := pinHook{FakeHost: fh}
				req := mkfsReq()
				req.Kind = kind
				r := Review(h, req)
				if r.Refused != "" || r.Digest == "" {
					t.Fatalf("%s blank review: %+v", kind, r)
				}
				if when == "before apply" {
					fh.SBs = sbs
				} else {
					h.onPin = func() { fh.SBs = sbs }
				}
				req.Mode, req.Digest = ModeApply, r.Digest
				out := Apply(context.Background(), h, req)
				if out.Refused == "" || len(fh.Runs) != 0 {
					t.Errorf("%s over %s %s: %+v runs %v", kind, fs, when, out, fh.Runs)
				}
				if when == "before apply" && (out.Code != CodePolicy || !strings.Contains(out.Refused, "holds a "+fs+" filesystem")) {
					t.Errorf("%s over %s before apply: %+v", kind, fs, out)
				}
			}
		}
	}
}

// btrfsDevices writes a Btrfs superblock's device count into img.
func btrfsDevices(img []byte, n uint64) []byte {
	binary.LittleEndian.PutUint64(img[64<<10+0x88:], n)
	return img
}

// A missing mkfs tool is refused at review with the package that provides it,
// before the disk is looked at.
func TestMissingMkfsToolNamesItsPackage(t *testing.T) {
	for _, kind := range []string{KindMkfsExt4, KindMkfsXFS, KindMkfsBtrfs} {
		h := &FakeHost{Missing: true}
		req := mkfsReq()
		req.Kind = kind
		if r := Review(h, req); r.Code != CodeUnavailable || !strings.Contains(r.Refused, "Install the pkg-of-"+MkfsTool(kind)+" package") {
			t.Errorf("%s: %+v", kind, r)
		}
	}
}

// Btrfs reports an anonymous device number in mountinfo field 3; the disk is
// still found busy through the mount source.
func TestMountBusyFindsBtrfsBySource(t *testing.T) {
	src := func(p string) string { return map[string]string{"/dev/vdc": "254:32", "/dev/vdc1": "254:33"}[p] }
	line := "40 30 0:52 / /srv/b ro,relatime shared:1 - btrfs /dev/vdc ro,space_cache=v2\n"
	if !mountBusy(line, "254:32", nil, src) {
		t.Error("whole-disk btrfs not busy")
	}
	if !mountBusy("40 30 0:53 / /srv/c rw - btrfs /dev/vdc1 rw\n", "254:32", map[string]bool{"254:33": true}, src) {
		t.Error("btrfs partition not busy")
	}
	if mountBusy(line, "254:48", nil, src) || mountBusy(line, "254:32", nil, nil) {
		t.Error("wrong disk or no resolver reported busy")
	}
	if got := mountSource(strings.Fields(line), src); got != "254:32" {
		t.Errorf("source %q", got)
	}
	// Codex review of #242, finding 2: an XFS or ext4 line keeps its device
	// number; its source path is not followed, even when it leads to the disk.
	for _, l := range []string{
		"40 30 8:17 / /srv/x rw - xfs /dev/vdc rw\n",
		"40 30 8:17 / /srv/x rw - ext4 /dev/vdc rw\n",
		"40 30 8:17 / /srv/x rw - btrfs /dev/vdc rw\n", // not anonymous
	} {
		if mountBusy(l, "254:32", nil, src) || mountSource(strings.Fields(l), src) != "" {
			t.Errorf("followed the source of %q", l)
		}
	}
}

// Council S2-pin finding 2: exit 0 with the same device number is a success
// only while the disk still reports the reviewed identity and no other disk
// reports it. Otherwise the result is uncertain, for GPT and ext4 alike.
func TestApplyIsUncertainWhenTheIdentityChanged(t *testing.T) {
	key := identityKey("wwn", testWWN)
	for name, c := range map[string]struct {
		after DeviceFact
		words string
	}{
		"identity gone": {DeviceFact{BlockDevice: true, Rdev: "254:0", Identities: []string{identityKey("wwn", "0x5000c500deadbe99")}}, "no longer reports the reviewed identity"},
		"no identities": {DeviceFact{BlockDevice: true, Rdev: "254:0"}, "no longer reports the reviewed identity"},
		"now shared":    {DeviceFact{BlockDevice: true, Rdev: "254:0", Identities: []string{key}, Shared: map[string]string{key: "sdz"}}, "another disk also reports the reviewed identity"},
		// Codex review of #237, finding 2: the reviewed extent is checked too.
		"moved": {DeviceFact{BlockDevice: true, Rdev: "254:0", Identities: []string{key}, Extent: "4096 1048576"}, "no longer has the reviewed start and size"},
	} {
		after := c.after
		for _, req := range []Request{gptReq(), mkfsReq()} {
			h := &FakeHost{Facts: func(n int) DeviceFact {
				if n >= 4 { // review, apply review, pinned review, then after the write
					return after
				}
				return ready()
			}}
			res := reviewThenApply(t, h, req)
			if res.Outcome != OutcomeUncertain || len(h.Runs) != 1 || strings.Contains(res.Message, "still matches") ||
				!strings.Contains(res.Message, c.words) ||
				(name == "now shared" || name == "moved") == strings.Contains(res.Message, "no longer reports") {
				t.Fatalf("%s %s: %+v runs=%d", name, req.Kind, res, len(h.Runs))
			}
			if res.ExitCode == nil || *res.ExitCode != 0 {
				t.Fatalf("%s %s: exit %v", name, req.Kind, res.ExitCode)
			}
		}
	}
	for _, req := range []Request{gptReq(), mkfsReq()} {
		h := &FakeHost{}
		if res := reviewThenApply(t, h, req); res.Outcome != OutcomeSucceeded {
			t.Fatalf("unchanged %s: %+v", req.Kind, res)
		}
	}
}

// The S2-pin identity rule covers the XFS and Btrfs formats too.
func TestXFSAndBtrfsAreUncertainWhenTheIdentityChanged(t *testing.T) {
	for _, kind := range []string{KindMkfsXFS, KindMkfsBtrfs} {
		req := mkfsReq()
		req.Kind = kind
		h := &FakeHost{Facts: func(n int) DeviceFact {
			if n >= 4 { // review, apply review, pinned review, then after the write
				return DeviceFact{BlockDevice: true, Rdev: "254:0"}
			}
			return ready()
		}}
		res := reviewThenApply(t, h, req)
		if res.Outcome != OutcomeUncertain || len(h.Runs) != 1 || !strings.Contains(res.Message, "no longer reports the reviewed identity") {
			t.Fatalf("%s: %+v runs=%d", kind, res, len(h.Runs))
		}
	}
}

// Codex review of #239, finding 1: the pin checks only the device number, so
// a disk replaced between the last review and the pin, with the same number
// and a stale link, must be caught by the review held under the pin. Nothing
// runs.
func TestApplyRefusesADiskReplacedBeforeThePin(t *testing.T) {
	for name, pinned := range map[string]DeviceFact{
		"other identity": {BlockDevice: true, Rdev: "254:0", Identities: []string{identityKey("wwn", "0x5000c500deadbe99")}},
		"identity shared": {BlockDevice: true, Rdev: "254:0", Identities: []string{identityKey("wwn", testWWN)},
			Shared: map[string]string{identityKey("wwn", testWWN): "sdz"}},
		"other extent": {BlockDevice: true, Rdev: "254:0", Identities: []string{identityKey("wwn", testWWN)}, Extent: "2048 4096"},
	} {
		for _, req := range []Request{gptReq(), mkfsReq()} {
			pinned := pinned
			h := &FakeHost{Facts: func(n int) DeviceFact {
				if n == 3 {
					return pinned
				}
				return ready()
			}}
			res := reviewThenApply(t, h, req)
			if res.Code != CodeConflict || len(h.Runs) != 0 || h.Pins != 1 || !strings.Contains(res.Refused, "nothing was written") {
				t.Fatalf("%s %s: %+v runs=%d pins=%d", name, req.Kind, res, len(h.Runs), h.Pins)
			}
			if _, err := h.Devs[0].Stat(); !errors.Is(err, os.ErrClosed) {
				t.Fatalf("%s %s: pinned device left open", name, req.Kind)
			}
		}
	}
}

// Codex review of #239, finding 3: the write and the GPT read-back both get
// the device the pin returned, still open.
func TestApplyRunsOnThePinnedDevice(t *testing.T) {
	for _, req := range []Request{gptReq(), mkfsReq()} {
		h := &FakeHost{}
		if res := reviewThenApply(t, h, req); res.Outcome != OutcomeSucceeded {
			t.Fatalf("%s: %+v", req.Kind, res)
		}
		want := 1
		if req.Kind == KindPartitionGPT {
			want = 2
		}
		if len(h.RunDevs) != want || h.Pins != 1 {
			t.Fatalf("%s: runs %d pins %d", req.Kind, len(h.RunDevs), h.Pins)
		}
		for i, d := range h.RunDevs {
			if d == nil || d != h.Devs[0] || !h.OpenAtRun[i] {
				t.Fatalf("%s run %d: not the pinned device or not open", req.Kind, i)
			}
		}
	}
}

// Codex second pass on #239, finding 2: the opener scan checks the related
// devices of the review before the pin. A partition that appears by the
// review under the pin changes the digest, so nothing runs.
func TestApplyRefusesWhenOnlyTheRelatedDevicesChange(t *testing.T) {
	for _, req := range []Request{gptReq(), mkfsReq()} {
		h := &FakeHost{Facts: func(n int) DeviceFact {
			f := ready()
			if n == 3 {
				f.Related = []string{"254:1"}
			}
			return f
		}}
		res := reviewThenApply(t, h, req)
		if res.Code != CodeConflict || len(h.Runs) != 0 {
			t.Fatalf("%s: %+v runs=%d", req.Kind, res, len(h.Runs))
		}
	}
	// The order the kernel lists them in does not matter.
	h := &FakeHost{Facts: func(n int) DeviceFact {
		f := ready()
		f.Related = []string{"254:1", "254:2"}
		if n >= 3 {
			f.Related = []string{"254:2", "254:1"}
		}
		return f
	}}
	if res := reviewThenApply(t, h, gptReq()); res.Outcome != OutcomeSucceeded {
		t.Fatalf("reordered: %+v", res)
	}
}

// Codex review of #239 round 3, finding 4: Apply pins the reviewed path and
// device number with the related devices the review saw, for a whole disk
// (its partitions) and for a partition (the disk and its siblings).
func TestApplyPinsWithTheReviewedRelatedDevices(t *testing.T) {
	for name, c := range map[string]struct {
		req     Request
		related []string
	}{
		"whole disk": {gptReq(), []string{"254:1", "254:2"}},
		"partition": {func() Request {
			r := mkfsReq()
			r.Device.ByID += "-part1"
			return r
		}(), []string{"254:0", "254:2"}},
	} {
		h := &FakeHost{Facts: func(int) DeviceFact {
			f := ready()
			f.Related = c.related
			if strings.HasSuffix(c.req.Device.ByID, "-part1") {
				f.Rdev, f.Extent = "254:1", "2048 4096"
			}
			return f
		}}
		out := reviewThenApply(t, h, c.req)
		if out.Outcome == "" {
			t.Fatalf("%s: %+v", name, out)
		}
		want := append([]string{c.req.Device.ByID, h.Facts(0).Rdev}, c.related...)
		if len(h.PinArgs) != 1 || !slices.Equal(h.PinArgs[0], want) {
			t.Errorf("%s: pinned %v, want %v", name, h.PinArgs, want)
		}
	}
}
