// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package storageapply

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

const testFSUUID = "3f1c2a9e-4401-4b7a-8c3d-001122334455"

// mountHost is a FakeHost with an in-memory /etc/fstab, mount points and a
// systemd that mounts the line's device when its unit starts.
type mountHost struct {
	*FakeHost
	fstab     string
	writes    int
	dirs      map[string]bool // existing empty directories
	mounted   map[string]MountState
	sb        []byte
	sbs       map[int64][]byte
	specs     map[string]string // fstab source → rdev
	startFail bool
	wrongDev  bool
	wrongRW   bool // systemd mounts read-write whatever the line says
	busy      bool
	calls     [][]string
	// Failure injection.
	stopErr        bool // systemctl stop does not return (the unmount still happens unless busy)
	mountsErr      bool // mountinfo cannot be read after systemctl runs
	reloadFails    int  // daemon-reload fails from this call on (0: never)
	reloads        int
	removeDirFails bool
	onStart        func(h *mountHost) // runs when the unit starts
	holders        []string           // devices holding the filesystem UUID (nil: the test disk only)
	holdersErr     error
	reloadHook     func() // runs on each daemon-reload
	startTimeout   bool   // systemctl start runs past its time (after mounting)
	makeDirErr     error
	stopFail       bool               // systemctl stop exits 1
	restores       int                // RestoreFstab calls (they keep the backup)
	onScan         func(h *mountHost) // runs during UUIDHolders
	unsynced       bool               // fstab writes land but their flush fails
}

func newMountHost() *mountHost {
	u := []byte{0x3f, 0x1c, 0x2a, 0x9e, 0x44, 0x01, 0x4b, 0x7a, 0x8c, 0x3d, 0x00, 0x11, 0x22, 0x33, 0x44, 0x55}
	return &mountHost{
		FakeHost: &FakeHost{}, fstab: "UUID=0a1b2c3d-0000-4000-8000-000000000001 / ext4 errors=remount-ro 0 1\n",
		dirs: map[string]bool{}, mounted: map[string]MountState{}, sb: superblock(ext4Magic, u),
		specs: map[string]string{"UUID=" + testFSUUID: "254:0"},
	}
}

// Superblock serves h.sb at the ext4 offset, or h.sbs when a test sets other
// offsets, and zeros elsewhere.
func (h *mountHost) Superblock(_ string, off int64) ([]byte, error) {
	if h.sbs != nil {
		if b, ok := h.sbs[off]; ok {
			return b, nil
		}
		return make([]byte, superblockSize), nil
	}
	if off == superblockOffset {
		return h.sb, nil
	}
	return make([]byte, superblockSize), nil
}
func (h *mountHost) ReadFstab() (string, error) { return h.fstab, nil }
func (h *mountHost) WriteFstab(expected, t string) error {
	if h.fstab != expected {
		return errFstabChanged
	}
	h.fstab = t
	h.writes++
	if h.unsynced {
		return errFstabUnsynced
	}
	return nil
}
func (h *mountHost) RestoreFstab(expected, t string) error {
	if h.fstab != expected {
		return errFstabChanged
	}
	h.fstab = t
	h.restores++
	if h.unsynced {
		return errFstabUnsynced
	}
	return nil
}
func (h *mountHost) MountPoint(p string) (bool, error) {
	if _, ok := h.mounted[p]; ok {
		return false, refuse(CodePolicy, p+" is already a mount point")
	}
	return !h.dirs[p], nil
}
func (h *mountHost) MakeDir(p string) (string, error) {
	if h.makeDirErr != nil {
		return "", h.makeDirErr
	}
	h.dirs[p] = true
	return "9:" + p, nil
}
func (h *mountHost) RemoveDir(p, id string) error {
	if h.removeDirFails || id != "9:"+p {
		return os.ErrPermission
	}
	delete(h.dirs, p)
	return nil
}
func (h *mountHost) MountedAt(p string) (MountState, bool, error) {
	if h.mountsErr && len(h.calls) > 0 {
		return MountState{}, false, unreadable("mounts")
	}
	r, ok := h.mounted[p]
	return r, ok, nil
}
func (h *mountHost) SpecRdev(s string) (string, bool) { r, ok := h.specs[s]; return r, ok }

func (h *mountHost) UUIDHolders(string) ([]string, error) {
	if h.onScan != nil {
		h.onScan(h)
	}
	if h.holders == nil {
		return []string{"254:0"}, h.holdersErr
	}
	return h.holders, h.holdersErr
}

// lineMount reports the type of the fstab line for path and whether it
// asks for ro.
func (h *mountHost) lineMount(path string) (string, bool) {
	for _, l := range strings.Split(h.fstab, "\n") {
		if f := strings.Fields(l); len(f) >= 4 && f[1] == path {
			return f[2], slices.Contains(strings.Split(f[3], ","), "ro")
		}
	}
	return "", false
}

func (h *mountHost) Run(ctx context.Context, argv []string, stdin []byte, t time.Duration, dev *os.File) (int, []byte, error) {
	if argv[0] != "systemctl" {
		return h.FakeHost.Run(ctx, argv, stdin, t, dev)
	}
	if !ValidArgv(argv) || dev != nil {
		panic("bad systemctl call: " + strings.Join(argv, " "))
	}
	h.calls = append(h.calls, argv)
	path := map[string]string{"mnt-data.mount": "/mnt/data"}[argv[len(argv)-1]]
	switch argv[1] {
	case "daemon-reload":
		h.reloads++
		if h.reloadHook != nil {
			h.reloadHook()
		}
		if h.reloadFails > 0 && h.reloads >= h.reloadFails {
			return 1, nil, nil
		}
	case "start":
		if h.onStart != nil {
			h.onStart(h)
		}
		if h.startFail {
			return 1, nil, nil
		}
		fstype, ro := h.lineMount(path)
		st := MountState{ID: "301", Rdev: "254:0", Root: "/", FSType: fstype, ReadOnly: ro && !h.wrongRW}
		if h.wrongDev {
			st.Rdev = "8:99"
		}
		h.mounted[path] = st
		if h.startTimeout {
			return -1, nil, ErrTimeout
		}
	case "stop":
		if !h.busy {
			delete(h.mounted, path)
		}
		if h.stopErr {
			return -1, nil, ErrTimeout
		}
		if h.stopFail {
			return 1, nil, nil
		}
	}
	return 0, nil, nil
}

func mountReq() Request {
	return Request{Version: ProtocolVersion, Mode: ModeReview, Kind: KindMountExt4, Device: dev(), Mount: &Mount{Path: "/mnt/data"}}
}

func unmountReq() Request {
	return Request{Version: ProtocolVersion, Mode: ModeReview, Kind: KindUnmount, Mount: &Mount{Path: "/mnt/data"}}
}

func mountThenApply(t *testing.T, h Host, req Request) Result {
	t.Helper()
	r := Review(h, req)
	if r.Refused != "" {
		t.Fatalf("review refused: %s", r.Refused)
	}
	req.Mode, req.Digest = ModeApply, r.Digest
	return Apply(context.Background(), h, req)
}

func TestMountAddsOneLineAndMounts(t *testing.T) {
	h := newMountHost()
	before := h.fstab
	r := Review(h, mountReq())
	if r.Refused != "" || r.Facts.FSUUID != testFSUUID || r.Facts.MountUnit != "mnt-data.mount" ||
		r.Facts.FstabLine != ManagedLine("ext4", testFSUUID, "/mnt/data", false) {
		t.Fatalf("review: %+v", r)
	}
	req := mountReq()
	req.Mode, req.Digest = ModeApply, r.Digest
	out := Apply(context.Background(), h, req)
	if out.Outcome != OutcomeSucceeded {
		t.Fatalf("apply: %+v", out)
	}
	if h.fstab != before+ManagedLine("ext4", testFSUUID, "/mnt/data", false)+"\n" || !h.dirs["/mnt/data"] || h.mounted["/mnt/data"].Rdev != "254:0" {
		t.Errorf("fstab %q dirs %v mounted %v", h.fstab, h.dirs, h.mounted)
	}
	want := []string{"systemctl daemon-reload", "systemctl start -- mnt-data.mount"}
	if len(h.calls) != 2 || strings.Join(h.calls[0], " ") != want[0] || strings.Join(h.calls[1], " ") != want[1] {
		t.Errorf("calls %v", h.calls)
	}
	if h.Pins != 0 {
		t.Error("a mount pinned the disk")
	}
}

func TestMountReadOnlyLine(t *testing.T) {
	h := newMountHost()
	req := mountReq()
	req.Mount.ReadOnly = true
	if out := mountThenApply(t, h, req); out.Outcome != OutcomeSucceeded || !strings.Contains(h.fstab, ",ro 0 2") {
		t.Fatalf("%+v\n%s", out, h.fstab)
	}
}

func TestMountRefusals(t *testing.T) {
	for name, c := range map[string]struct {
		set  func(*mountHost, *Request)
		code string
	}{
		"not ext4": {func(h *mountHost, _ *Request) { h.sb = superblock(0x4d44, nil) }, CodePolicy},
		"path already in fstab": {func(h *mountHost, _ *Request) {
			h.fstab += "LABEL=other /mnt/data xfs defaults 0 2\n"
		}, CodeConflict},
		"same UUID already in fstab": {func(h *mountHost, _ *Request) {
			h.fstab += "UUID=" + strings.ToUpper(testFSUUID) + " /srv/old ext4 defaults 0 2\n"
		}, CodeConflict},
		"same disk by another name": {func(h *mountHost, _ *Request) {
			h.fstab += "LABEL=data /srv/old ext4 defaults 0 2\n"
			h.specs["LABEL=data"] = "254:0"
		}, CodeConflict},
		"mounted": {func(h *mountHost, _ *Request) {
			h.Facts = func(int) DeviceFact { f := ready(); f.Mounted = true; return f }
		}, CodePolicy},
		"storage label": {func(h *mountHost, _ *Request) {
			h.Facts = func(int) DeviceFact { f := ready(); f.Member = "LVM physical volume"; return f }
		}, CodePolicy},
		"identity not reported": {func(h *mountHost, _ *Request) {
			h.Facts = func(int) DeviceFact { f := ready(); f.Identities = nil; return f }
		}, CodePolicy},
		"mount point in use": {func(h *mountHost, _ *Request) { h.mounted["/mnt/data"] = MountState{Rdev: "8:1"} }, CodePolicy},
		// Codex review of #240, finding 1: a UUID that leads to another
		// device (a cloned filesystem) or to none.
		"UUID leads elsewhere":       {func(h *mountHost, _ *Request) { h.specs["UUID="+testFSUUID] = "8:99" }, CodeConflict},
		"UUID leads nowhere":         {func(h *mountHost, _ *Request) { delete(h.specs, "UUID="+testFSUUID) }, CodeConflict},
		"path outside /mnt and /srv": {func(_ *mountHost, r *Request) { r.Mount.Path = "/etc/x" }, CodeBadRequest},
		"unreadable fstab line":      {func(h *mountHost, _ *Request) { h.fstab += "lonely\n" }, CodePolicy},
		"no systemctl":               {func(h *mountHost, _ *Request) { h.Missing = true }, CodeUnavailable},
	} {
		h := newMountHost()
		req := mountReq()
		c.set(h, &req)
		r := Review(h, req)
		if r.Refused == "" || r.Code != c.code {
			t.Errorf("%s: %+v", name, r)
		}
		if h.writes != 0 || len(h.calls) != 0 {
			t.Errorf("%s: changed something", name)
		}
	}
}

// A mount that does not come up is rolled back: the old table, no new
// directory, and the result says so. Something wrong that was mounted is
// uncertain even when the rollback succeeds (Codex review of #240, findings
// 1 and 7).
func TestMountRollsBack(t *testing.T) {
	for name, c := range map[string]struct {
		set     func(*mountHost, *Request)
		outcome string
	}{
		"start fails": {func(h *mountHost, _ *Request) { h.startFail = true }, OutcomeFailed},
		// Codex review of #240 round 2: a start that ran past its time is
		// uncertain even when it is undone.
		"start times out": {func(h *mountHost, _ *Request) { h.startTimeout = true }, OutcomeUncertain},
		"wrong device":    {func(h *mountHost, _ *Request) { h.wrongDev = true }, OutcomeUncertain},
		"read-write despite ro": {func(h *mountHost, r *Request) {
			h.wrongRW = true
			r.Mount.ReadOnly = true
		}, OutcomeUncertain},
		"UUID moves before the start": {func(h *mountHost, _ *Request) {
			h.reloadHook = func() { h.specs["UUID="+testFSUUID] = "8:99" }
		}, OutcomeFailed},
		"clone appears before the start": {func(h *mountHost, _ *Request) {
			h.reloadHook = func() { h.holders = []string{"254:0", "8:99"} }
		}, OutcomeFailed},
		"identity changes after the mount": {func(h *mountHost, _ *Request) {
			h.Facts = func(n int) DeviceFact {
				f := ready()
				if n >= 3 { // review, apply review, then after the mount
					f.Identities = nil
				}
				return f
			}
		}, OutcomeUncertain},
	} {
		h := newMountHost()
		req := mountReq()
		c.set(h, &req)
		before := h.fstab
		out := mountThenApply(t, h, req)
		if out.Outcome != c.outcome || !strings.Contains(out.Message, "/etc/fstab was restored") {
			t.Errorf("%s: %+v", name, out)
		}
		if h.fstab != before || h.dirs["/mnt/data"] {
			t.Errorf("%s: fstab %q dirs %v", name, h.fstab, h.dirs)
		}
		if _, ok := h.mounted["/mnt/data"]; ok {
			t.Errorf("%s: left mounted", name)
		}
		// Codex review of #240 round 2: the rollback keeps the backup of
		// the table the forward change wrote.
		if h.writes != 1 || h.restores != 1 {
			t.Errorf("%s: %d writes with backup, %d restores", name, h.writes, h.restores)
		}
	}
}

// /etc/fstab edited by someone else after the review: conflict, nothing runs.
func TestMountConflictsOnChangedFstab(t *testing.T) {
	h := newMountHost()
	r := Review(h, mountReq())
	h.fstab += "# edited\n"
	req := mountReq()
	req.Mode, req.Digest = ModeApply, r.Digest
	if out := Apply(context.Background(), h, req); out.Code != CodeConflict || len(h.calls) != 0 || h.writes != 0 {
		t.Fatalf("%+v calls=%v", out, h.calls)
	}
}

func TestUnmountRemovesOnlyItsLine(t *testing.T) {
	h := newMountHost()
	if out := mountThenApply(t, h, mountReq()); out.Outcome != OutcomeSucceeded {
		t.Fatal(out)
	}
	h.fstab += "LABEL=keep /srv/keep ext4 defaults 0 2\n"
	h.calls = nil
	out := mountThenApply(t, h, unmountReq())
	if out.Outcome != OutcomeSucceeded {
		t.Fatalf("%+v", out)
	}
	if strings.Contains(h.fstab, "/mnt/data") || !strings.Contains(h.fstab, "/srv/keep") || !strings.Contains(h.fstab, " / ext4") {
		t.Errorf("fstab:\n%s", h.fstab)
	}
	if _, ok := h.mounted["/mnt/data"]; ok || !h.dirs["/mnt/data"] {
		t.Errorf("mounted %v dirs %v (the directory is kept)", h.mounted, h.dirs)
	}
	if len(h.calls) != 2 || h.calls[0][1] != "stop" || h.calls[1][1] != "daemon-reload" {
		t.Errorf("calls %v", h.calls)
	}
}

func TestUnmountBusyKeepsFstab(t *testing.T) {
	h := newMountHost()
	mountThenApply(t, h, mountReq())
	h.busy = true
	before := h.fstab
	if out := mountThenApply(t, h, unmountReq()); out.Outcome != OutcomeFailed || h.fstab != before {
		t.Fatalf("%+v\n%s", out, h.fstab)
	}
}

func TestUnmountRefusesForeignLines(t *testing.T) {
	h := newMountHost()
	h.fstab += "LABEL=x /mnt/data ext4 defaults 0 2\n"
	if r := Review(h, unmountReq()); r.Code != CodePolicy {
		t.Fatalf("%+v", r)
	}
	req := unmountReq()
	req.Device = dev()
	if r := Review(newMountHost(), req); r.Code != CodeBadRequest {
		t.Fatalf("unmount with a device: %+v", r)
	}
}

func TestSystemctlGrammar(t *testing.T) {
	for _, a := range [][]string{
		{"systemctl", "daemon-reload"}, {"systemctl", "start", "--", "mnt-data.mount"}, {"systemctl", "stop", "--", `srv-a\x2db.mount`},
	} {
		if !ValidArgv(a) || UsesDevice(a) {
			t.Errorf("refused %v", a)
		}
	}
	for _, a := range [][]string{
		{"systemctl", "restart", "--", "mnt-data.mount"}, {"systemctl", "start", "mnt-data.mount"},
		{"systemctl", "start", "--", "ssh.service"}, {"systemctl", "start", "--", "-.mount"}, {"systemctl", "daemon-reexec"},
		{"systemctl", "stop", "--", "home.mount"}, {"systemctl", "daemon-reload", "--now"},
	} {
		if ValidArgv(a) {
			t.Errorf("accepted %v", a)
		}
	}
}

// mountedHost has /mnt/data mounted and listed, ready for an unmount.
func mountedHost(t *testing.T) *mountHost {
	t.Helper()
	h := newMountHost()
	if out := mountThenApply(t, h, mountReq()); out.Outcome != OutcomeSucceeded {
		t.Fatal(out)
	}
	h.calls = nil
	return h
}

// Codex review of #240, finding 4: an unmount never stops a filesystem other
// than the one its line names, at review or after one appeared since.
func TestUnmountRefusesAForeignMount(t *testing.T) {
	h := mountedHost(t)
	h.mounted["/mnt/data"] = MountState{Rdev: "8:50", FSType: "ext4"}
	if r := Review(h, unmountReq()); r.Code != CodeConflict {
		t.Fatalf("foreign mount: %+v", r)
	}
	h = mountedHost(t)
	r := Review(h, unmountReq())
	h.mounted["/mnt/data"] = MountState{Rdev: "8:50", FSType: "ext4"}
	req := unmountReq()
	req.Mode, req.Digest = ModeApply, r.Digest
	if out := Apply(context.Background(), h, req); out.Code != CodeConflict || len(h.calls) != 0 {
		t.Fatalf("replaced after review: %+v calls=%v", out, h.calls)
	}
}

// Codex review of #240, finding 6: a systemctl error is checked against the
// mounts; only "still mounted" is a failure, the rest is uncertain.
func TestUnmountReconcilesSystemctlErrors(t *testing.T) {
	for name, c := range map[string]struct {
		set     func(*mountHost)
		outcome string
		words   string
	}{
		"stop times out but unmounts": {func(h *mountHost) { h.stopErr = true }, OutcomeUncertain, "is no longer mounted"},
		// Codex review of #240 round 2: a stop that ran past its time may
		// still unmount, so it is not a failure.
		"stop times out, still mounted": {func(h *mountHost) {
			h.stopErr = true
			h.busy = true
		}, OutcomeUncertain, "may yet be unmounted"},
		"stop fails, still mounted": {func(h *mountHost) {
			h.stopFail = true
			h.busy = true
		}, OutcomeFailed, "is still mounted"},
		"mounts unreadable after stop": {func(h *mountHost) { h.mountsErr = true }, OutcomeUncertain, "could not be read"},
		"reload fails":                 {func(h *mountHost) { h.reloadFails = h.reloads + 1 }, OutcomeUncertain, "daemon-reload"},
	} {
		h := mountedHost(t)
		c.set(h)
		before := h.fstab
		out := mountThenApply(t, h, unmountReq())
		if out.Outcome != c.outcome || !strings.Contains(out.Message, c.words) {
			t.Errorf("%s: %+v", name, out)
		}
		if name != "reload fails" && h.fstab != before {
			t.Errorf("%s: fstab changed", name)
		}
	}
}

// Codex review of #240, findings 3 and 6: an edit to /etc/fstab during the
// mount is never overwritten, and a rollback step that fails is uncertain.
func TestMountRollbackNeverHidesAFailure(t *testing.T) {
	for name, c := range map[string]struct {
		set   func(*mountHost)
		words string
	}{
		"fstab edited during the start": {func(h *mountHost) {
			h.startFail = true
			h.onStart = func(h *mountHost) { h.fstab += "# admin edit\n" }
		}, "changed by someone else"},
		"reload fails in the rollback": {func(h *mountHost) {
			h.startFail = true
			h.reloadFails = 2
		}, "daemon-reload"},
		"directory not removed": {func(h *mountHost) {
			h.startFail = true
			h.removeDirFails = true
		}, "could not be removed"},
		"mounts unreadable": {func(h *mountHost) {
			h.wrongDev = true
			h.mountsErr = true
		}, "could not be confirmed unmounted"},
	} {
		h := newMountHost()
		c.set(h)
		out := mountThenApply(t, h, mountReq())
		if out.Outcome != OutcomeUncertain || !strings.Contains(out.Message, c.words) {
			t.Errorf("%s: %+v", name, out)
		}
		if name == "fstab edited during the start" && !strings.Contains(h.fstab, "# admin edit") {
			t.Errorf("%s: the edit was lost:\n%s", name, h.fstab)
		}
	}
}

// Codex review of #242, finding 1: a filesystem UUID another block device
// also carries (a cloned disk) is refused at review; udev could link the
// copy at boot. An unreadable scan refuses too.
func TestMountRefusesADuplicateUUID(t *testing.T) {
	for name, c := range map[string]struct {
		holders []string
		err     error
		code    string
	}{
		"clone":           {[]string{"8:99", "254:0"}, nil, CodeConflict},
		"only elsewhere":  {[]string{"8:99"}, nil, CodeConflict},
		"none":            {[]string{}, nil, CodeConflict},
		"scan unreadable": {nil, refuse(CodeUnavailable, "/dev/sdz could not be read"), CodeUnavailable},
	} {
		h := newMountHost()
		h.holders, h.holdersErr = c.holders, c.err
		if r := Review(h, mountReq()); r.Code != c.code || h.writes != 0 {
			t.Errorf("%s: %+v writes %d", name, r, h.writes)
		}
	}
}

// Codex review of #240 round 2 (and #242 round 2, finding 2): a refusal
// before systemctl start never stops a mount. A filesystem someone mounts
// at the path meanwhile stays mounted; the commands run are exactly the
// two reloads.
func TestMountPreStartRefusalNeverStops(t *testing.T) {
	foreign := MountState{ID: "77", Rdev: "8:50", Root: "/", FSType: "xfs"}
	for name, c := range map[string]struct {
		hook  func(h *mountHost)
		words string
	}{
		"UUID moves": {func(h *mountHost) { h.specs["UUID="+testFSUUID] = "8:99" }, "no longer leads"},
		// An administrator mounts at the path while the helper scans the
		// devices, and the scan finds a clone.
		"clone appears": {func(h *mountHost) {
			h.holders = []string{"254:0", "8:99"}
			h.onScan = func(h *mountHost) { h.mounted["/mnt/data"] = foreign }
		}, "same filesystem UUID"},
		"mounted over by hand": {func(h *mountHost) { h.mounted["/mnt/data"] = foreign }, "is already a mount point"},
		"directory removed":    {func(h *mountHost) { delete(h.dirs, "/mnt/data") }, "changed before the mount"},
	} {
		h := newMountHost()
		h.dirs["/mnt/data"] = true
		before := h.fstab
		h.reloadHook = func() {
			if h.reloads == 1 {
				c.hook(h)
			}
		}
		out := mountThenApply(t, h, mountReq())
		if out.Outcome != OutcomeFailed || !strings.Contains(out.Message, c.words) || !strings.Contains(out.Message, "nothing was mounted") {
			t.Errorf("%s: %+v", name, out)
		}
		want := [][]string{{"systemctl", "daemon-reload"}, {"systemctl", "daemon-reload"}}
		if !slices.EqualFunc(h.calls, want, slices.Equal) {
			t.Errorf("%s: ran %v", name, h.calls)
		}
		if st, ok := h.mounted["/mnt/data"]; ok && st != foreign {
			t.Errorf("%s: %+v mounted", name, st)
		}
		if (name == "clone appears" || name == "mounted over by hand") && h.mounted["/mnt/data"] != foreign {
			t.Errorf("%s: the foreign mount was stopped", name)
		}
		if h.fstab != before || h.restores != 1 {
			t.Errorf("%s: fstab %q restores %d", name, h.fstab, h.restores)
		}
	}
}

// Codex review of #240 round 2: a mount point MakeDir created but could
// not set up or remove is reported, never "nothing was changed".
func TestMountReportsAMountPointLeftBehind(t *testing.T) {
	for err, outcome := range map[error]string{errDirLeft: OutcomeUncertain, os.ErrPermission: OutcomeFailed} {
		h := newMountHost()
		h.makeDirErr = err
		out := mountThenApply(t, h, mountReq())
		if out.Outcome != outcome || h.writes != 0 || len(h.calls) != 0 {
			t.Errorf("%v: %+v writes=%d calls=%v", err, out, h.writes, h.calls)
		}
	}
}

// Codex review of #240 round 2: each step is in the journal before it runs.
func TestMountJournalsEachStep(t *testing.T) {
	var steps []string
	old := StepLog
	StepLog = func(s string) { steps = append(steps, s) }
	t.Cleanup(func() { StepLog = old })
	h := newMountHost()
	if out := mountThenApply(t, h, mountReq()); out.Outcome != OutcomeSucceeded {
		t.Fatalf("%+v", out)
	}
	want := []string{"mkdir /mnt/data", "write /etc/fstab: add " + ManagedLine("ext4", testFSUUID, "/mnt/data", false),
		"systemctl daemon-reload", "systemctl start -- mnt-data.mount"}
	if !slices.Equal(steps, want) {
		t.Errorf("journal:\n%q\nwant\n%q", steps, want)
	}
}

// Codex review of #240 round 2: the unmount digest binds the very mount
// reviewed, and a bind mount of part of the filesystem is not the line's.
func TestUnmountBindsTheReviewedMount(t *testing.T) {
	h := mountedHost(t)
	r := Review(h, unmountReq())
	st := h.mounted["/mnt/data"]
	st.ID = "999" // unmounted and mounted again from the same disk
	h.mounted["/mnt/data"] = st
	req := unmountReq()
	req.Mode, req.Digest = ModeApply, r.Digest
	calls := len(h.calls)
	if out := Apply(context.Background(), h, req); out.Code != CodeConflict || len(h.calls) != calls {
		t.Fatalf("remounted after review: %+v", out)
	}
	st.Root = "/sub"
	h.mounted["/mnt/data"] = st
	if r := Review(h, unmountReq()); r.Code != CodeConflict {
		t.Errorf("bind mount: %+v", r)
	}
}

// A daemon-reload that fails before the start leaves any mount alone: no
// stop runs, and a filesystem mounted at the path meanwhile stays.
func TestMountReloadFailureNeverStops(t *testing.T) {
	h := newMountHost()
	foreign := MountState{ID: "77", Rdev: "8:50", Root: "/", FSType: "xfs"}
	h.reloadFails = 1
	h.reloadHook = func() { h.mounted["/mnt/data"] = foreign }
	out := mountThenApply(t, h, mountReq())
	if out.Outcome != OutcomeUncertain || !strings.Contains(out.Message, "daemon-reload") {
		t.Errorf("%+v", out)
	}
	for _, c := range h.calls {
		if c[1] != "daemon-reload" {
			t.Errorf("ran %v", c)
		}
	}
	if h.mounted["/mnt/data"] != foreign {
		t.Error("the foreign mount was stopped")
	}
}

type unreadableAfterStart struct{ *mountHost }

func (h unreadableAfterStart) MountedAt(path string) (MountState, bool, error) {
	if n := len(h.calls); n > 0 && h.calls[n-1][1] == "start" {
		return MountState{}, false, unreadable("mounts")
	}
	return h.mountHost.MountedAt(path)
}

func TestMountReadbackErrorReportsCause(t *testing.T) {
	h := unreadableAfterStart{newMountHost()}
	before := h.fstab
	out := mountThenApply(t, h, mountReq())
	if out.Outcome != OutcomeUncertain || !strings.Contains(out.Message, unreadable("mounts").Error()) ||
		strings.Contains(out.Message, "did not show a mount") || strings.Contains(out.Message, "nothing was mounted") {
		t.Fatalf("%+v", out)
	}
	if _, mounted := h.mounted["/mnt/data"]; mounted || h.fstab != before || h.restores != 1 {
		t.Fatalf("rollback: mounted=%v fstab=%q restores=%d", mounted, h.fstab, h.restores)
	}
}

// A table that was replaced but not flushed is a change: a mount undoes it and
// starts nothing, an unmount finishes; neither reports "nothing changed".
func TestFstabUnsyncedIsNotReportedAsUnchanged(t *testing.T) {
	h := newMountHost()
	h.unsynced = true
	before := h.fstab
	out := mountThenApply(t, h, mountReq())
	if out.Outcome != OutcomeUncertain || !strings.Contains(out.Message, "could not be flushed") || h.fstab != before || h.restores != 1 || len(h.dirs) != 0 {
		t.Fatalf("mount: %+v fstab=%q restores=%d dirs=%v", out, h.fstab, h.restores, h.dirs)
	}
	for _, c := range h.calls {
		if c[1] == "start" || c[1] == "stop" {
			t.Errorf("ran %v", c)
		}
	}

	h = newMountHost()
	if out := mountThenApply(t, h, mountReq()); out.Outcome != OutcomeSucceeded {
		t.Fatalf("%+v", out)
	}
	h.unsynced = true
	out = mountThenApply(t, h, Request{Version: ProtocolVersion, Kind: KindUnmount, Mount: &Mount{Path: "/mnt/data"}})
	if out.Outcome != OutcomeUncertain || !strings.Contains(out.Message, "line removed, but that could not be flushed") || h.fstab != before || h.reloads != 2 {
		t.Fatalf("unmount: %+v fstab=%q reloads=%d", out, h.fstab, h.reloads)
	}

	// Both the flush and the reload fail: both are reported.
	h = newMountHost()
	if out := mountThenApply(t, h, mountReq()); out.Outcome != OutcomeSucceeded {
		t.Fatalf("%+v", out)
	}
	h.unsynced, h.reloadFails = true, 2
	out = mountThenApply(t, h, Request{Version: ProtocolVersion, Kind: KindUnmount, Mount: &Mount{Path: "/mnt/data"}})
	if !strings.Contains(out.Message, "could not be flushed") || !strings.Contains(out.Message, "daemon-reload") {
		t.Fatalf("both: %+v", out)
	}
}
