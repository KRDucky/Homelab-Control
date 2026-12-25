// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package storageapply

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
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
	relink      map[string]string   // by-id path -> the device it now leads to (rdevOf only)
	pvs         map[string]bool     // by-id paths pvcreate has run on
	registered  map[string]bool     // by-id paths lvmdevices --adddev has run on
	corigSeg    string              // segtype of the RAID LV under a cache, if not the profile
	imageOn     map[int]string      // RAID image -> the by-id path lvs reports it on
	cvolOn      string              // the by-id path lvs reports the cache volume on
	pvReads     [][]string          // every pvs command
	dropImage   int                 // RAID image lvs leaves out, when > 0
	topDevices  string              // devices lvs reports for the cached LV, if not media_corig(0)
	originDevs  string              // devices lvs reports for the RAID LV, if not its images
	imageSize   string              // size lvs reports for each image, if not the geometry's
	extraRows   []string            // further lvs rows
	metaOn      map[int]string      // RAID metadata LV -> the by-id path lvs reports it on
	lvmconfig   *string             // lvmconfig's answer, if not the devicesFile one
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
		if h.lvmconfig != nil {
			return 0, []byte(*h.lvmconfig), nil
		}
		if h.devicesFile {
			return 0, []byte("use_devicesfile=1\n"), nil
		}
		return 0, []byte("use_devicesfile=0\n"), nil
	case "vgcreate":
		h.vgs = append(h.vgs, argv[9])
	case "pvcreate":
		if h.pvs == nil {
			h.pvs = map[string]bool{}
		}
		for _, d := range argv[6:] {
			h.pvs[d] = true
		}
	case "lvmdevices":
		if h.registered == nil {
			h.registered = map[string]bool{}
		}
		if !h.pvs[argv[3]] {
			panic("lvmdevices --adddev before pvcreate: " + argv[3])
		}
		h.registered[argv[3]] = true
	case "pvs":
		h.pvReads = append(h.pvReads, argv)
		rows := []string{}
		for _, d := range slices.Sorted(maps.Keys(h.pvs)) {
			if argv[2] == "--devices" && !slices.Contains(strings.Split(argv[3], ","), d) || argv[2] != "--devices" && !h.registered[d] {
				continue
			}
			rows = append(rows, fmt.Sprintf(`{"pv_name":%q,"vg_name":"tank2","pv_pe_count":"%d","pv_uuid":"x"}`, d, int(pe(h.sizes[d]))+h.pvPEDelta))
		}
		return 0, []byte(`{"report":[{"pv":[` + strings.Join(rows, ",") + `]}]}`), nil
	case "lvs":
		h.created["lvs"] = true
		seg := "raid6"
		if h.segtype != "" {
			seg = h.segtype
		}
		var size, mode, profile string
		var data []string
		cached := false
		for _, c := range h.calls {
			if c[1] == "lvcreate" && c[5] == "--type" {
				i := slices.Index(c, "-l")
				n := c[i+1]
				var e uint64
				fmt.Sscan(n, &e)
				size = fmt.Sprint(e * LVMExtent)
				data = c[slices.Index(c, "--")+2:]
				profile = c[6]
			}
			if c[1] == "lvconvert" {
				cached, mode = true, c[10]
			}
		}
		sized := func(name, seg, size, devs, mode string) string {
			return fmt.Sprintf(`{"lv_name":%q,"segtype":%q,"lv_size":%q,"lv_uuid":"Abc-123","cache_mode":%q,"devices":%q}`, name, seg, size, mode, devs)
		}
		row := func(name, seg, devs, mode string) string { return sized(name, seg, size, devs, mode) }
		raid, rows := "media", []string{}
		if cached {
			raid = "media_corig"
		}
		var images []string
		for i := range data {
			images = append(images, fmt.Sprintf("%s_rimage_%d(0)", raid, i))
		}
		origin := strings.Join(images, ",")
		if h.originDevs != "" {
			origin = h.originDevs
		}
		var total uint64
		fmt.Sscan(size, &total)
		imgSize := fmt.Sprint(total / dataStripes(profile, len(data)))
		if h.imageSize != "" {
			imgSize = h.imageSize
		}
		if cached {
			corig := seg
			if h.corigSeg != "" {
				corig = h.corigSeg
			}
			cvol := lvmDiskID(len(data) + 1)
			if h.cvolOn != "" {
				cvol = h.cvolOn
			}
			top := "media_corig(0)"
			if h.topDevices != "" {
				top = h.topDevices
			}
			rows = append(rows, row("media", "cache", top, mode), row("[media_corig]", corig, origin, ""), row("[media_ssd_cvol]", "linear", cvol+"(0)", ""))
		} else {
			rows = append(rows, row("media", seg, origin, ""))
		}
		for i, d := range data {
			if h.dropImage > 0 && i == h.dropImage {
				continue
			}
			if o, ok := h.imageOn[i]; ok {
				d = o
			}
			m := d
			if o, ok := h.metaOn[i]; ok {
				m = o
			}
			rows = append(rows, sized(fmt.Sprintf("[%s_rimage_%d]", raid, i), "linear", imgSize, d+"(1)", ""), sized(fmt.Sprintf("[%s_rmeta_%d]", raid, i), "linear", "4194304", m+"(0)", ""))
		}
		rows = append(rows, h.extraRows...)
		return 0, []byte(`{"report":[{"lv":[` + strings.Join(rows, ",") + `]}]}`), nil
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
		if r, ok := h.relink[p]; ok {
			return r, true, nil
		}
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
	// Six disks, and the SSD once more just before its pvcreate.
	if h.Pins != 7 || h.PinArgs[6][0] != d(6) {
		t.Errorf("pinned %d times (%v), want 7", h.Pins, h.PinArgs)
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

// Codex review of #241, finding 4: each disk enters the devices file once,
// after it reads back as its PV: the data disks after vgcreate, the SSD after
// its own pvcreate and vgextend. Then the group must be found without
// --devices, as at boot.
func TestLVMAddsPVsToADevicesFile(t *testing.T) {
	h := newLVMHost(5, 2*gib)
	stubRdevs(t, h)
	h.devicesFile = true
	if out := lvmApply(t, h, withCache(lvmReq(5, "raid6"), 5)); out.Outcome != OutcomeSucceeded {
		t.Fatalf("%+v", out)
	}
	var got []string
	for _, c := range h.calls {
		if c[1] == "lvmdevices" {
			got = append(got, "adddev "+c[3])
		} else {
			got = append(got, c[1])
		}
	}
	want := []string{"pvcreate", "vgcreate"}
	for i := 1; i <= 5; i++ {
		want = append(want, "adddev "+lvmDiskID(i))
	}
	want = append(want, "lvcreate", "pvcreate", "vgextend", "adddev "+lvmDiskID(6), "lvcreate", "lvconvert")
	if !slices.Equal(got, want) {
		t.Fatalf("order\n got %v\nwant %v", got, want)
	}
	// pvs: the data disks, the SSD, then discovery without --devices.
	if len(h.pvReads) != 3 || h.pvReads[0][2] != "--devices" || h.pvReads[1][2] != "--devices" || !slices.Equal(h.pvReads[2], pvsDiscoveryArgv()) {
		t.Fatalf("pvs reads %v", h.pvReads)
	}

	// Without a devices file nothing is added and no discovery read runs.
	h = newLVMHost(5, 2*gib)
	stubRdevs(t, h)
	if out := lvmApply(t, h, withCache(lvmReq(5, "raid6"), 5)); out.Outcome != OutcomeSucceeded || len(h.registered) != 0 || len(h.pvReads) != 2 {
		t.Fatalf("%+v registered %v reads %d", out, h.registered, len(h.pvReads))
	}
}

// The SSD must read back as its PV, in the group with its extents, before it
// is registered or used for the cache.
func TestLVMChecksTheCachePV(t *testing.T) {
	h := newLVMHost(5, 2*gib)
	stubRdevs(t, h)
	h.devicesFile = true
	h.onRun = func(argv []string) {
		if argv[1] == "vgextend" {
			delete(h.pvs, lvmDiskID(6)) // the SSD is not a PV after all
		}
	}
	out := lvmApply(t, h, withCache(lvmReq(5, "raid6"), 5))
	if out.Outcome != OutcomeUncertain || !strings.Contains(out.Message, "the SSD does not read back") || h.registered[lvmDiskID(6)] {
		t.Fatalf("%+v registered %v", out, h.registered)
	}
	if last := h.calls[len(h.calls)-1]; last[1] != "vgextend" {
		t.Fatalf("ran on after the failed check: %v", last)
	}
}

// The group must be found as the host finds it at boot.
func TestLVMChecksDiscoveryThroughTheDevicesFile(t *testing.T) {
	h := newLVMHost(5, 2*gib)
	stubRdevs(t, h)
	h.devicesFile = true
	h.onRun = func(argv []string) {
		if argv[1] == "lvconvert" {
			delete(h.registered, lvmDiskID(3)) // the entry did not stick
		}
	}
	out := lvmApply(t, h, withCache(lvmReq(5, "raid6"), 5))
	if out.Outcome != OutcomeUncertain || !strings.Contains(out.Message, "devices file") {
		t.Fatalf("%+v", out)
	}
}

// Codex review of #241, finding 5: a cached volume whose cache LV reads back
// right but whose RAID underneath does not is not reported created.
func TestLVMChecksTheRAIDUnderTheCache(t *testing.T) {
	for name, c := range map[string]struct {
		set  func(h *lvmHost)
		want string
	}{
		"origin segtype":         {func(h *lvmHost) { h.corigSeg = "raid5" }, "media_corig is raid5, not raid6"},
		"image elsewhere":        {func(h *lvmHost) { h.imageOn = map[int]string{2: lvmDiskID(6)} }, "image 2 of media_corig"},
		"two images on one disk": {func(h *lvmHost) { h.imageOn = map[int]string{4: lvmDiskID(1)} }, "image 4 of media_corig"},
		"image missing":          {func(h *lvmHost) { h.imageOn = map[int]string{}; h.dropImage = 4 }, "image 4 of media_corig or its metadata is missing"},
		// Codex review of #241 round 2, finding 5: the origin's own link to
		// its images, every row accounted for, and the image geometry.
		"origin built from other images": {func(h *lvmHost) {
			h.originDevs = "media_corig_rimage_0(0),media_corig_rimage_1(0),media_corig_rimage_2(0),media_corig_rimage_3(0),other_rimage_4(0)"
		}, "is not built from its 5 images"},
		"origin missing an image": {func(h *lvmHost) {
			h.originDevs = "media_corig_rimage_0(0),media_corig_rimage_1(0),media_corig_rimage_2(0),media_corig_rimage_3(0)"
		}, "is not built from its 5 images"},
		"origin with no devices": {func(h *lvmHost) { h.originDevs = " " }, "is not built from its 5 images"},
		"row listed twice": {func(h *lvmHost) {
			h.extraRows = []string{`{"lv_name":"[media_corig_rimage_1]","segtype":"linear","lv_size":"1","lv_uuid":"x","cache_mode":"","devices":"/dev/disk/by-id/other(1)"}`}
		}, "listed media_corig_rimage_1 twice"},
		"LV not created here": {func(h *lvmHost) {
			h.extraRows = []string{`{"lv_name":"[media_corig_rimage_5]","segtype":"linear","lv_size":"1","lv_uuid":"x","cache_mode":"","devices":"/dev/disk/by-id/other(1)"}`}
		}, "holds media_corig_rimage_5, which was not created here"},
		"image of the wrong size": {func(h *lvmHost) { h.imageSize = "4096" }, "image 0 of media_corig is linear of 4096 bytes"},
		"metadata elsewhere":      {func(h *lvmHost) { h.metaOn = map[int]string{3: lvmDiskID(6)} }, "image 3 of media_corig"},
		"cache elsewhere":         {func(h *lvmHost) { h.cvolOn = lvmDiskID(2) }, "not on the reviewed SSD"},
		"caches another LV":       {func(h *lvmHost) { h.topDevices = "other_corig(0)" }, "does not cache media_corig"},
	} {
		h := newLVMHost(5, 2*gib)
		stubRdevs(t, h)
		c.set(h)
		out := lvmApply(t, h, withCache(lvmReq(5, "raid6"), 5))
		if out.Outcome != OutcomeUncertain || !strings.Contains(out.Message, c.want) {
			t.Errorf("%s: %+v", name, out)
		}
	}
	// Uncached: the images are checked the same way.
	h := newLVMHost(5, 2*gib)
	stubRdevs(t, h)
	h.imageOn = map[int]string{0: lvmDiskID(2)}
	if out := lvmApply(t, h, lvmReq(5, "raid6")); out.Outcome != OutcomeUncertain || !strings.Contains(out.Message, "image") {
		t.Errorf("uncached: %+v", out)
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
		pvsArgv(all), vgNamesArgv(), lvsArgv(all, "tank2"), devicesFileArgv(), addDevArgv(all[0]), pvsDiscoveryArgv(),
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
		append(pvsDiscoveryArgv(), "--config", "devices/use_devicesfile=0"),
		{"lvm", "pvs"},
		append(slices.Clone(lvsArgv(all, "tank2"))[:13], "tank2", "extra"),
		slices.Delete(slices.Clone(lvsArgv(all, "tank2")), 4, 5), // without -a
	}
	for _, a := range bad {
		if ValidArgv(a) {
			t.Errorf("accepted %v", a)
		}
	}
	for _, n := range []string{"tank2", "media", "a", "vg_01", "mycache", "backupsnapshot"} {
		if !ValidLVMName(n) {
			t.Errorf("refused name %q", n)
		}
	}
	for _, n := range []string{"", "Tank", "1vg", "a-b", "x_rmeta", "x_vdata", "pvmove1", "snapshot", strings.Repeat("a", 32), "a b"} {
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

// Codex review of #241, finding 2: LVM opens disks by path. A path relinked
// after the review held under the pins stops the run before the next
// command: nothing written when it happens before the first one, uncertain
// with the commands done when later; the relinked disk gets no write.
func TestLVMStopsWhenAPathIsRelinked(t *testing.T) {
	h := newLVMHost(5, 2*gib)
	stubRdevs(t, h)
	h.relink = map[string]string{}
	h.onPin = func(byID string) {
		if byID == lvmDiskID(5) {
			h.relink[lvmDiskID(2)] = "8:999"
		}
	}
	out := lvmApply(t, h, lvmReq(5, "raid6"))
	if out.Outcome != OutcomeFailed || !strings.Contains(out.Message, "nothing was written") || len(h.calls) != 0 {
		t.Fatalf("before the first command: %+v calls %v", out, h.calls)
	}

	h = newLVMHost(5, 2*gib)
	stubRdevs(t, h)
	h.relink = map[string]string{}
	h.onRun = func(argv []string) {
		if argv[1] == "vgcreate" {
			h.relink[lvmDiskID(6)] = "8:999" // the cache SSD
		}
	}
	out = lvmApply(t, h, withCache(lvmReq(5, "raid6"), 5))
	if out.Outcome != OutcomeUncertain || !strings.Contains(out.Message, lvmDiskID(6)) || !strings.Contains(out.Message, "pvcreate, vgcreate") {
		t.Fatalf("after vgcreate: %+v", out)
	}
	for _, c := range h.calls[2:] {
		if slices.Contains(c, lvmDiskID(6)) {
			t.Fatalf("the relinked SSD was written: %v", c)
		}
	}
}

// Codex review of #241, finding 1: a token reviewed with a disk as a data
// disk cannot be applied with it as the cache, nor the other way round.
func TestLVMDigestBindsDiskRoles(t *testing.T) {
	h := newLVMHost(3, 2*gib)
	stubRdevs(t, h)
	three := Review(h, lvmReq(3, "raid1"))
	twoAndCache := Review(h, withCache(lvmReq(2, "raid1"), 2))
	// withCache names disk 3 as the cache: the same three disks in the same
	// order, one moved from data to cache.
	if three.Refused != "" || twoAndCache.Refused != "" {
		t.Fatalf("%+v %+v", three, twoAndCache)
	}
	if three.Digest == twoAndCache.Digest {
		t.Fatal("the same digest for three data disks and two data disks plus a cache")
	}
	for _, c := range []struct {
		review Result
		apply  Request
	}{{three, withCache(lvmReq(2, "raid1"), 2)}, {twoAndCache, lvmReq(3, "raid1")}} {
		req := c.apply
		req.Mode, req.Digest = ModeApply, c.review.Digest
		if out := Apply(context.Background(), h, req); out.Code != CodeConflict || len(h.calls) != 0 {
			t.Fatalf("role swap accepted: %+v calls %v", out, h.calls)
		}
	}
}

// Codex review of #241, finding 3: the helper refuses a disk that holds a
// filesystem or partition table, at review and when one appears before apply.
func TestLVMRefusesANonBlankDisk(t *testing.T) {
	h := newLVMHost(5, 2*gib)
	stubRdevs(t, h)
	f := h.facts[lvmDiskID(4)]
	f.Signature = "an ext2/3/4 filesystem"
	h.facts[lvmDiskID(4)] = f
	if r := Review(h, lvmReq(5, "raid6")); r.Code != CodePolicy || !strings.Contains(r.Refused, "ext2/3/4") {
		t.Fatalf("review: %+v", r)
	}
	h = newLVMHost(5, 2*gib)
	stubRdevs(t, h)
	h.onPin = func(byID string) {
		if byID == lvmDiskID(5) {
			f := h.facts[lvmDiskID(4)]
			f.Signature = "an XFS filesystem"
			h.facts[lvmDiskID(4)] = f
		}
	}
	if out := lvmApply(t, h, lvmReq(5, "raid6")); out.Refused == "" || !strings.Contains(out.Refused, "nothing was written") || len(h.calls) != 0 {
		t.Fatalf("signature before apply: %+v calls %v", out, h.calls)
	}
}

func TestFSSignature(t *testing.T) {
	disk := func(off int, magic string) []byte {
		b := make([]byte, 2<<20)
		copy(b[off:], magic)
		return b
	}
	for want, b := range map[string][]byte{
		"an ext2/3/4 filesystem": disk(0x438, "\x53\xef"),
		"an XFS filesystem":      disk(0, "XFSB"),
		"a Btrfs filesystem":     disk(0x10040, "_BHRfS_M"),
		"a LUKS header":          disk(0, "LUKS\xba\xbe"),
		"a swap area":            disk(4086, "SWAPSPACE2"),
		"an ISO 9660 filesystem": disk(0x8001, "CD001"),
		"a GPT partition table":  disk(512, "EFI PART"),
		"an MBR or boot sector":  disk(510, "\x55\xaa"),
		"an F2FS filesystem":     disk(0x400, "\x10\x20\xf5\xf2"),
		"a ReiserFS filesystem":  disk(0x10034, "ReIsEr2Fs"),
		"a JFS filesystem":       disk(0x8000, "JFS1"),
		"a bcache superblock":    disk(0x1018, "\xc6\x85\x73\xf6\x4e\x1a\x45\xca\x82\x65\xf5\x7f\x48\xba\x6d\x81"),
		"":                       make([]byte, 2<<20),
	} {
		if got, err := fsSignature(bytes.NewReader(b), int64(len(b))); err != nil || got != want {
			t.Errorf("%q: got %q %v", want, got, err)
		}
	}
	for page := 8192; page <= 65536; page *= 2 { // swap from a host with larger pages
		b := disk(page-10, "SWAPSPACE2")
		if got, _ := fsSignature(bytes.NewReader(b), int64(len(b))); got != "a swap area" {
			t.Errorf("swap, %d byte pages: %q", page, got)
		}
	}
	for _, off := range []int{1 << 20, 2 << 20, 4 << 20} {
		b := make([]byte, 5<<20)
		copy(b[off:], "SKUL\xba\xbe")
		if got, err := laterHeaders(bytes.NewReader(b), int64(len(b))); err != nil || got != "a LUKS header" {
			t.Errorf("LUKS2 header at %d: %q %v", off, got, err)
		}
	}
	luks := disk(0x8000, "SKUL\xba\xbe")
	if got, _ := fsSignature(bytes.NewReader(luks), int64(len(luks))); got != "a LUKS header" {
		t.Errorf("LUKS2 secondary header: %q", got)
	}
	if _, err := laterHeaders(errReader{}, 2<<20); err == nil {
		t.Error("an unread last sector was taken as blank")
	}
	if _, err := fsSignature(errReader{}, 2<<20); err == nil {
		t.Error("a read error was taken as blank")
	}
}

type errReader struct{}

func (errReader) ReadAt([]byte, int64) (int, error) { return 0, errors.New("EIO") }

// Codex review of #241 round 2, finding 6: an lvmconfig answer that is
// neither 0 nor 1 stops the run as uncertain; it never turns the devices
// file checks off.
func TestLVMRefusesAnUnknownDevicesFileAnswer(t *testing.T) {
	for _, answer := range []string{"", "\n", "use_devicesfile = 1\n", "use_devicesfile=yes\n", "garbage"} {
		h := newLVMHost(5, 2*gib)
		stubRdevs(t, h)
		h.lvmconfig = &answer
		out := lvmApply(t, h, lvmReq(5, "raid6"))
		if out.Outcome != OutcomeUncertain || !strings.Contains(out.Message, "neither 0 nor 1") {
			t.Errorf("%q: %+v", answer, out)
		}
		if h.created["lvs"] {
			t.Errorf("%q: went on to the logical volume", answer)
		}
		for _, c := range h.calls {
			if c[1] == "lvcreate" {
				t.Errorf("%q: ran %v", answer, c)
			}
		}
	}
}

// Codex review of #241 round 2, finding 1: the SSD is checked again just
// before its own pvcreate. A program that opened it, or a filesystem written
// to it, while the RAID was built stops the run before the SSD is touched.
func TestLVMChecksTheSSDAgainBeforeWritingIt(t *testing.T) {
	ssd := lvmDiskID(6)
	for name, change := range map[string]func(h *lvmHost){
		"opened":      func(h *lvmHost) { h.PinErr = refuse(CodePolicy, "pid 4242 (dd) has the disk open") },
		"formatted":   func(h *lvmHost) { f := h.facts[ssd]; f.Signature = "an F2FS filesystem"; h.facts[ssd] = f },
		"partitioned": func(h *lvmHost) { f := h.facts[ssd]; f.Related = []string{"8:81"}; h.facts[ssd] = f },
		"replaced":    func(h *lvmHost) { f := h.facts[ssd]; f.Identities = nil; h.facts[ssd] = f },
	} {
		h := newLVMHost(5, 2*gib)
		stubRdevs(t, h)
		h.onRun = func(argv []string) {
			if argv[1] == "lvcreate" {
				change(h)
			}
		}
		out := lvmApply(t, h, withCache(lvmReq(5, "raid6"), 5))
		if out.Outcome != OutcomeUncertain || !strings.Contains(out.Message, "so it was not touched") || !strings.Contains(out.Message, "lvcreate") {
			t.Errorf("%s: %+v", name, out)
		}
		for _, c := range h.calls {
			if slices.Contains(c, ssd) && c[1] != "lvcreate" || c[1] == "vgextend" {
				t.Errorf("%s: ran %v", name, c)
			}
		}
	}
}

// Codex review of #241 round 2, finding 2: Disks.signature (what Inspect
// fills DeviceFact.Signature from) reads the disk itself, then udev's probe
// record, and a disk udev has no record of is not blank.
func TestSignatureReadsTheDiskThenUdev(t *testing.T) {
	root := t.TempDir()
	d := Disks{Root: root}
	img := func(off int, magic string) string {
		b := make([]byte, 2<<20)
		copy(b[off:], magic)
		return string(b)
	}
	for name, c := range map[string]struct {
		disk, udev, want string
	}{
		"F2FS on the disk":     {img(0x400, "\x10\x20\xf5\xf2"), "E:ID_SERIAL=x\n", "an F2FS filesystem"},
		"blank, udev agrees":   {img(0, ""), "E:ID_SERIAL=x\n", ""},
		"backup GPT, 512":      {img(2<<20-512, "EFI PART"), "E:ID_SERIAL=x\n", "a backup GPT partition table"},
		"backup GPT, 4096":     {img(2<<20-4096, "EFI PART"), "E:ID_SERIAL=x\n", "a backup GPT partition table"},
		"udev names a type":    {img(0, ""), "E:ID_FS_TYPE=zfs_member\nE:ID_FS_USAGE=filesystem\n", "a zfs_member signature (found by udev)"},
		"udev names a table":   {img(0, ""), "E:ID_PART_TABLE_TYPE=dos\n", "a dos signature (found by udev)"},
		"udev value sanitised": {img(0, ""), "E:ID_FS_TYPE=a;rm -rf /\n", "a arm-rf signature (found by udev)"},
		"no udev record":       {img(0, ""), "", "content udev has not probed (no udev record)"},
	} {
		writeFile(t, filepath.Join(root, "dev/sdz"), c.disk)
		os.Remove(filepath.Join(root, "run/udev/data/b8:240"))
		if c.udev != "" {
			writeFile(t, filepath.Join(root, "run/udev/data/b8:240"), c.udev)
		}
		if got, err := d.signature("/dev/sdz", "8:240"); err != nil || got != c.want {
			t.Errorf("%s: %q %v", name, got, err)
		}
	}
	// A blank disk with the F2FS filesystem written under the pin refuses
	// the LVM create (the fake host serves DeviceFact.Signature).
	h := newLVMHost(5, 2*gib)
	stubRdevs(t, h)
	r := Review(h, lvmReq(5, "raid6"))
	f := h.facts[lvmDiskID(3)]
	f.Signature = "an F2FS filesystem"
	h.facts[lvmDiskID(3)] = f
	req := lvmReq(5, "raid6")
	req.Mode, req.Digest = ModeApply, r.Digest
	if out := Apply(context.Background(), h, req); out.Code != CodePolicy || !strings.Contains(out.Refused, "F2FS") || len(h.calls) != 0 {
		t.Errorf("F2FS under the pin: %+v %v", out, h.calls)
	}
}

// lvm(8): a group cannot have the name of anything in /dev. vgcreate would
// say so only after pvcreate had written, so the review refuses first.
func TestLVMRefusesANameTakenInDev(t *testing.T) {
	h := newLVMHost(5, 2*gib)
	stubRdevs(t, h)
	req := lvmReq(5, "raid6")
	req.LVM.VG = "null"
	if r := Review(h, req); r.Code != CodeConflict || !strings.Contains(r.Refused, "/dev/null") {
		t.Fatalf("%+v", r)
	}
	d := Disks{Root: t.TempDir()}
	writeFile(t, filepath.Join(d.Root, "dev/null"), "")
	for name, want := range map[string]bool{"null": true, "tank": false} {
		if got, err := d.DevExists(name); err != nil || got != want {
			t.Errorf("%s: %v %v", name, got, err)
		}
	}
}
