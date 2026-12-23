// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package storageapply

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"homelab-control/backend/internal/storagecap"
)

const gib = 1 << 30

// lvmHost is a FakeHost with several disks and an LVM that records what it
// was asked to do.
type lvmHost struct {
	*FakeHost
	sizes       map[string]uint64 // by-id -> bytes
	facts       map[string]DeviceFact
	vgs         []string
	devicesFile bool
	failAt      string // lvm command that exits 5
	pvPEDelta   int    // pvs reports this many extents more than planned
	segtype     string // lvs segtype override
	calls       [][]string
	created     map[string]bool
	onRun       func(argv []string) // called for each recorded write command
	onPin       func(byID string)   // called after each pin
}

func (h *lvmHost) Pin(byID, rdev string, related []string) (*os.File, error) {
	f, err := h.FakeHost.Pin(byID, rdev, related)
	if err == nil && h.onPin != nil {
		h.onPin(byID)
	}
	return f, err
}

func lvmDiskID(i int) string { return fmt.Sprintf("/dev/disk/by-id/wwn-0x5000c5000000%04x", i) }
func lvmDiskWWN(i int) string {
	return fmt.Sprintf("naa.5000c5000000%04x", i)
}

func newLVMHost(n int, size uint64) *lvmHost {
	h := &lvmHost{FakeHost: &FakeHost{}, sizes: map[string]uint64{}, facts: map[string]DeviceFact{}, created: map[string]bool{}}
	for i := 1; i <= n+1; i++ { // the last one is the SSD
		id := lvmDiskID(i)
		h.sizes[id] = size
		if i == n+1 {
			h.sizes[id] = size / 4
		}
		h.facts[id] = DeviceFact{BlockDevice: true, Rdev: fmt.Sprintf("8:%d", i*16), Identities: []string{identityKey("wwn", lvmDiskWWN(i))}}
	}
	return h
}

func (h *lvmHost) Inspect(byID string) (DeviceFact, error) {
	f, ok := h.facts[byID]
	if !ok {
		return DeviceFact{}, refuse(CodeConflict, "no such device")
	}
	return f, nil
}

func (h *lvmHost) Geometry(rdev string) (uint64, uint64, error) {
	for id, f := range h.facts {
		if f.Rdev == rdev {
			return 512, h.sizes[id], nil
		}
	}
	return 0, 0, refuse(CodeConflict, "no such device")
}

func (h *lvmHost) Tooling(string) storagecap.Tooling {
	return storagecap.Tooling{Family: "debian", Required: []storagecap.ToolItem{{ID: "lvm", Package: "lvm2", Installed: !h.Missing}}}
}

func pe(size uint64) uint64 { return (size - lvmPEStart) / LVMExtent }

func (h *lvmHost) Run(_ context.Context, argv []string, _ []byte, _ time.Duration, dev *os.File) (int, []byte, error) {
	if !ValidArgv(argv) || dev != nil {
		panic("bad lvm call: " + strings.Join(argv, " "))
	}
	if argv[1] != "vgs" && argv[1] != "pvs" && argv[1] != "lvs" && argv[1] != "lvmconfig" {
		h.calls = append(h.calls, argv)
		if h.onRun != nil {
			h.onRun(argv)
		}
	}
	if argv[1] == h.failAt {
		return 5, nil, nil
	}
	switch argv[1] {
	case "vgs":
		rows := []string{}
		for _, v := range h.vgs {
			rows = append(rows, fmt.Sprintf(`{"vg_name":%q}`, v))
		}
		return 0, []byte(`{"report":[{"vg":[` + strings.Join(rows, ",") + `]}]}`), nil
	case "lvmconfig":
		if h.devicesFile {
			return 0, []byte("use_devicesfile=1\n"), nil
		}
		return 0, []byte("use_devicesfile=0\n"), nil
	case "vgcreate":
		h.vgs = append(h.vgs, argv[9])
	case "pvs":
		devs := strings.Split(argv[3], ",")
		rows := []string{}
		for _, d := range devs {
			rows = append(rows, fmt.Sprintf(`{"pv_name":%q,"vg_name":"tank2","pv_pe_count":"%d","pv_uuid":"x"}`, d, int(pe(h.sizes[d]))+h.pvPEDelta))
		}
		return 0, []byte(`{"report":[{"pv":[` + strings.Join(rows, ",") + `]}]}`), nil
	case "lvs":
		h.created["lvs"] = true
		seg := "raid6"
		if h.segtype != "" {
			seg = h.segtype
		}
		var size, mode string
		for _, c := range h.calls {
			if c[1] == "lvcreate" && c[5] == "--type" {
				i := slices.Index(c, "-l")
				n := c[i+1]
				var e uint64
				fmt.Sscan(n, &e)
				size = fmt.Sprint(e * LVMExtent)
			}
			if c[1] == "lvconvert" {
				seg, mode = "cache", c[10]
			}
		}
		return 0, []byte(fmt.Sprintf(`{"report":[{"lv":[{"lv_name":"media","segtype":%q,"lv_size":%q,"lv_uuid":"Abc-123","cache_mode":%q}]}]}`, seg, size, mode)), nil
	}
	return 0, nil, nil
}

func lvmReq(n int, profile string) Request {
	l := &LVM{VG: "tank2", LV: "media", Profile: profile}
	for i := 1; i <= n; i++ {
		l.Disks = append(l.Disks, Device{ByID: lvmDiskID(i), IdentityKind: "wwn", IdentityValue: lvmDiskWWN(i)})
	}
	return Request{Version: ProtocolVersion, Mode: ModeReview, Kind: KindLVMRAIDCreate, LVM: l}
}

func withCache(r Request, n int) Request {
	r.LVM.Cache = &Device{ByID: lvmDiskID(n + 1), IdentityKind: "wwn", IdentityValue: lvmDiskWWN(n + 1)}
	return r
}

// samePV resolves pvs names with rdevOf; the fixture names are by-id paths.
func stubRdevs(t *testing.T, h *lvmHost) {
	old := rdevOf
	rdevOf = func(p string) (string, bool, error) {
		f, ok := h.facts[p]
		return f.Rdev, ok, nil
	}
	t.Cleanup(func() { rdevOf = old })
}

func lvmApply(t *testing.T, h *lvmHost, req Request) Result {
	t.Helper()
	r := Review(h, req)
	if r.Refused != "" {
		t.Fatalf("review refused: %s", r.Refused)
	}
	req.Mode, req.Digest = ModeApply, r.Digest
	return Apply(context.Background(), h, req)
}

// The owner's reference configuration: RAID6 over five disks and an SSD cache.
func TestLVMRAID6WithCache(t *testing.T) {
	h := newLVMHost(5, 2*gib)
	stubRdevs(t, h)
	req := withCache(lvmReq(5, "raid6"), 5)
	r := Review(h, req)
	if r.Refused != "" {
		t.Fatal(r.Refused)
	}
	// 2 GiB disk: (2048-1)/4 = 511 extents; raid6 over 5: 3 data legs of 510.
	if r.Facts.LVM == nil || r.Facts.LVM.Extents != 1530 || r.Facts.LVM.UsableBytes != 1530*LVMExtent || r.Facts.LVM.CachePE != 127 {
		t.Fatalf("facts %+v", r.Facts.LVM)
	}
	if len(h.calls) != 0 {
		t.Fatal("review wrote something")
	}
	req.Mode, req.Digest = ModeApply, r.Digest
	out := Apply(context.Background(), h, req)
	if out.Outcome != OutcomeSucceeded || out.Facts.LVM.LVUUID != "Abc-123" {
		t.Fatalf("%+v", out)
	}
	var got []string
	for _, c := range h.calls {
		got = append(got, c[1]+" "+strings.Join(c[4:], " "))
	}
	all := strings.Join(h.calls[0][3:4], "")
	d := func(i int) string { return lvmDiskID(i) }
	data := strings.Join([]string{d(1), d(2), d(3), d(4), d(5)}, " ")
	want := []string{
		"pvcreate --yes -- " + data,
		"vgcreate --addtag homelab-control -s 4m -- tank2 " + data,
		"lvcreate --yes --type raid6 -i 3 -l 1530 -n media -- tank2 " + data,
		"pvcreate --yes -- " + d(6),
		"vgextend -- tank2 " + d(6),
		"lvcreate --yes -l 127 -n media_ssd -- tank2 " + d(6),
		"lvconvert --yes --type cache --cachevol tank2/media_ssd --cachemode writethrough -- tank2/media",
	}
	if !slices.Equal(got, want) {
		t.Errorf("commands:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if all != data[:len(d(1))]+","+strings.Join([]string{d(2), d(3), d(4), d(5), d(6)}, ",") {
		t.Errorf("--devices %s", all)
	}
	if h.Pins != 6 {
		t.Errorf("pinned %d disks, want 6", h.Pins)
	}
}

func TestLVMProfilesAndGeometry(t *testing.T) {
	for _, c := range []struct {
		profile string
		n       int
		extents uint64
		geom    string
	}{
		{"raid1", 2, 510, "-m 1"},
		{"raid5", 3, 1020, "-i 2"},
		{"raid10", 4, 1020, "-i 2 -m 1"},
	} {
		h := newLVMHost(c.n, 2*gib)
		stubRdevs(t, h)
		h.segtype = c.profile
		out := lvmApply(t, h, lvmReq(c.n, c.profile))
		if out.Outcome != OutcomeSucceeded || out.Facts.LVM.Extents != c.extents {
			t.Errorf("%s: %+v %+v", c.profile, out, out.Facts.LVM)
			continue
		}
		lc := strings.Join(h.calls[2], " ")
		if !strings.Contains(lc, "--type "+c.profile+" "+c.geom+" -l "+fmt.Sprint(c.extents)+" ") {
			t.Errorf("%s: %s", c.profile, lc)
		}
	}
}

func TestLVMRefusals(t *testing.T) {
	for name, c := range map[string]struct {
		req  func() Request
		set  func(*lvmHost)
		code string
	}{
		"too few disks for raid6": {func() Request { return lvmReq(4, "raid6") }, nil, CodeBadRequest},
		"odd raid10":              {func() Request { return lvmReq(5, "raid10") }, nil, CodeBadRequest},
		"unknown profile":         {func() Request { return lvmReq(5, "raid0") }, nil, CodeBadRequest},
		"bad vg name": {func() Request {
			r := lvmReq(5, "raid6")
			r.LVM.VG = "Tank"
			return r
		}, nil, CodeBadRequest},
		"reserved lv name": {func() Request {
			r := lvmReq(5, "raid6")
			r.LVM.LV = "x_rimage"
			return r
		}, nil, CodeBadRequest},
		"existing vg": {func() Request { return lvmReq(5, "raid6") }, func(h *lvmHost) { h.vgs = []string{"tank2"} }, CodeConflict},
		"same disk twice": {func() Request {
			r := lvmReq(5, "raid6")
			r.LVM.Disks[4] = r.LVM.Disks[0]
			return r
		}, nil, CodeBadRequest},
		"cache is a data disk": {func() Request {
			r := lvmReq(5, "raid6")
			r.LVM.Cache = &r.LVM.Disks[0]
			return r
		}, nil, CodeBadRequest},
		"writeback without cache": {func() Request {
			r := lvmReq(5, "raid6")
			r.LVM.Writeback = true
			return r
		}, nil, CodeBadRequest},
		"disk with partitions": {func() Request { return lvmReq(5, "raid6") }, func(h *lvmHost) {
			f := h.facts[lvmDiskID(3)]
			f.Related = []string{"8:49"}
			h.facts[lvmDiskID(3)] = f
		}, CodePolicy},
		"disk with an LVM label": {func() Request { return lvmReq(5, "raid6") }, func(h *lvmHost) {
			f := h.facts[lvmDiskID(2)]
			f.Member = "LVM physical volume"
			h.facts[lvmDiskID(2)] = f
		}, CodePolicy},
		"mounted disk": {func() Request { return lvmReq(5, "raid6") }, func(h *lvmHost) {
			f := h.facts[lvmDiskID(5)]
			f.Mounted = true
			h.facts[lvmDiskID(5)] = f
		}, CodePolicy},
		"partition path": {func() Request {
			r := lvmReq(5, "raid6")
			r.LVM.Disks[0].ByID += "-part1"
			return r
		}, nil, CodeBadRequest},
		"a single device too": {func() Request {
			r := lvmReq(5, "raid6")
			r.Device = r.LVM.Disks[0]
			return r
		}, nil, CodeBadRequest},
		"no lvm2": {func() Request { return lvmReq(5, "raid6") }, func(h *lvmHost) { h.Missing = true }, CodeUnavailable},
	} {
		h := newLVMHost(5, 2*gib)
		if c.set != nil {
			c.set(h)
		}
		r := Review(h, c.req())
		if r.Refused == "" || r.Code != c.code {
			t.Errorf("%s: %+v", name, r)
		}
		if len(h.calls) != 0 {
			t.Errorf("%s: ran %v", name, h.calls)
		}
	}
}

// A volume group whose extents differ from the plan stops before lvcreate.
func TestLVMStopsWhenPVsDoNotReadBack(t *testing.T) {
	h := newLVMHost(5, 2*gib)
	stubRdevs(t, h)
	h.pvPEDelta = -1
	out := lvmApply(t, h, lvmReq(5, "raid6"))
	if out.Outcome != OutcomeUncertain || !strings.Contains(out.Message, "no logical volume was created") {
		t.Fatalf("%+v", out)
	}
	for _, c := range h.calls {
		if c[1] == "lvcreate" {
			t.Fatal("lvcreate ran")
		}
	}
}

func TestLVMStopsAtTheFirstFailure(t *testing.T) {
	h := newLVMHost(5, 2*gib)
	stubRdevs(t, h)
	h.failAt = "vgcreate"
	out := lvmApply(t, h, lvmReq(5, "raid6"))
	if out.Outcome != OutcomeUncertain || !strings.Contains(out.Message, "vgcreate exited with status 5. Commands that exited 0 before it: pvcreate.") {
		t.Fatalf("%+v", out)
	}
	if len(h.calls) != 2 {
		t.Errorf("ran %d commands", len(h.calls))
	}
}

func TestLVMAddsPVsToADevicesFile(t *testing.T) {
	h := newLVMHost(5, 2*gib)
	stubRdevs(t, h)
	h.devicesFile = true
	if out := lvmApply(t, h, withCache(lvmReq(5, "raid6"), 5)); out.Outcome != OutcomeSucceeded {
		t.Fatalf("%+v", out)
	}
	n := 0
	for _, c := range h.calls {
		if c[1] == "lvmdevices" {
			n++
		}
	}
	if n != 6 {
		t.Errorf("%d lvmdevices --adddev calls, want 6", n)
	}
}

func TestLVMPinRefusalRunsNothing(t *testing.T) {
	h := newLVMHost(5, 2*gib)
	stubRdevs(t, h)
	h.PinErr = refuse(CodePolicy, "another program (pid 7 (dd)) has the disk open")
	out := lvmApply(t, h, lvmReq(5, "raid6"))
	if out.Refused == "" || len(h.calls) != 0 {
		t.Fatalf("%+v %v", out, h.calls)
	}
}

func TestLVMDigestBindsTheLayout(t *testing.T) {
	h := newLVMHost(6, 2*gib)
	stubRdevs(t, h)
	r := Review(h, lvmReq(5, "raid6"))
	req := lvmReq(5, "raid6")
	req.LVM.LV = "other"
	req.Mode, req.Digest = ModeApply, r.Digest
	if out := Apply(context.Background(), h, req); out.Code != CodeConflict || len(h.calls) != 0 {
		t.Fatalf("%+v", out)
	}
}

func TestLVMGrammar(t *testing.T) {
	all := []string{lvmDiskID(1), lvmDiskID(2), lvmDiskID(3), lvmDiskID(4), lvmDiskID(5)}
	for _, a := range [][]string{
		pvcreateArgv(all, all),
		vgcreateArgv(all, "tank2", all),
		lvcreateRAIDArgv(all, "raid6", 1530, "media", "tank2", all),
		lvcreateCacheArgv(all, 127, "media", "tank2", all[4]),
		lvconvertCacheArgv(all, "tank2", "media", "writeback"),
		pvsArgv(all), vgNamesArgv(), lvsArgv(all, "tank2"), devicesFileArgv(), addDevArgv(all[0]),
	} {
		if !ValidArgv(a) {
			t.Errorf("refused %v", a)
		}
		if UsesDevice(a) {
			t.Errorf("%v would get the pinned device", a)
		}
	}
	bad := [][]string{
		append(pvcreateArgv(all, all[:1]), "-ff"),
		{"lvm", "pvcreate", "--devices", all[0], "-ff", "--yes", "--", all[0]},
		{"lvm", "pvcreate", "--devices", all[0], "--yes", "--", all[1]}, // operand outside --devices
		{"lvm", "pvcreate", "--devices", "/dev/sda", "--yes", "--", "/dev/sda"},
		{"lvm", "vgremove", "--devices", all[0], "--", "tank2"},
		{"lvm", "lvremove", "-y", "tank2/media"},
		lvcreateRAIDArgv(all[:4], "raid6", 10, "media", "tank2", all[:4]), // raid6 needs 5
		lvcreateRAIDArgv(all, "raid0", 10, "media", "tank2", all),
		{"lvm", "lvcreate", "--devices", lvmDevices(all), "--yes", "--type", "raid6", "-i", "3", "-l", "100%FREE", "-n", "media", "--", "tank2", all[0], all[1], all[2], all[3], all[4]},
		{"lvm", "lvcreate", "--devices", lvmDevices(all), "--yes", "--type", "raid6", "-i", "2", "-l", "10", "-n", "media", "--", "tank2", all[0], all[1], all[2], all[3], all[4]},
		{"lvm", "lvconvert", "--devices", lvmDevices(all), "--yes", "--type", "cache", "--cachevol", "tank2/media_ssd", "--cachemode", "passthrough", "--", "tank2/media"},
		{"lvm", "vgs", "--reportformat", "json", "-o", "vg_name", "--config", "x"},
		{"lvm", "lvmdevices", "--deldev", all[0]},
		{"lvm", "pvcreate", "--devices", all[0] + "," + all[0], "--yes", "--", all[0]},
		{"/usr/sbin/lvm", "pvs"},
	}
	for _, a := range bad {
		if ValidArgv(a) {
			t.Errorf("accepted %v", a)
		}
	}
	for _, n := range []string{"tank2", "media", "a", "vg_01"} {
		if !ValidLVMName(n) {
			t.Errorf("refused name %q", n)
		}
	}
	for _, n := range []string{"", "Tank", "1vg", "a-b", "x_rmeta", "mycache", "pvmove1", strings.Repeat("a", 32), "a b"} {
		if ValidLVMName(n) {
			t.Errorf("accepted name %q", n)
		}
	}
}

// Council S2-pin finding 2, carried to LVM create: the volume reads back, but
// a disk that kept its device number no longer reports the reviewed identity
// as its own. The result is uncertain, never succeeded.
func TestLVMIsUncertainWhenADiskIdentityChanged(t *testing.T) {
	words := map[string]string{
		"identity gone": "no longer reports the reviewed identity",
		"now shared":    "another disk also reports the reviewed identity",
	}
	for name, change := range map[string]func(DeviceFact) DeviceFact{
		"identity gone": func(f DeviceFact) DeviceFact {
			f.Identities = []string{identityKey("wwn", "naa.5000c500deadbe99")}
			return f
		},
		"now shared": func(f DeviceFact) DeviceFact {
			f.Shared = map[string]string{f.Identities[0]: "sdz"}
			return f
		},
	} {
		h := newLVMHost(5, 2*gib)
		stubRdevs(t, h)
		h.onRun = func(argv []string) {
			if argv[1] == "lvcreate" {
				id := lvmDiskID(3)
				h.facts[id] = change(h.facts[id])
			}
		}
		out := lvmApply(t, h, lvmReq(5, "raid6"))
		if out.Outcome != OutcomeUncertain || !strings.Contains(out.Message, lvmDiskID(3)) ||
			!strings.Contains(out.Message, words[name]) ||
			(name == "now shared") == strings.Contains(out.Message, "no longer reports") {
			t.Fatalf("%s: %+v", name, out)
		}
	}
}

// Independent review of #239, finding 1, carried to LVM: a disk replaced
// with the same device number between the last review and the pins is
// caught by the review held under the pins, and nothing runs.
func TestLVMRefusesADiskReplacedBeforeThePins(t *testing.T) {
	h := newLVMHost(5, 2*gib)
	stubRdevs(t, h)
	h.onPin = func(byID string) {
		if byID == lvmDiskID(5) {
			f := h.facts[lvmDiskID(3)]
			f.Identities = []string{identityKey("wwn", "naa.5000c500deadbe99")}
			h.facts[lvmDiskID(3)] = f
		}
	}
	out := lvmApply(t, h, lvmReq(5, "raid6"))
	if out.Code != CodeConflict || !strings.Contains(out.Refused, "nothing was written") || len(h.calls) != 0 {
		t.Fatalf("%+v calls %v", out, h.calls)
	}
}
