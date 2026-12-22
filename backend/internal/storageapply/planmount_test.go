// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package storageapply

import (
	"context"
	"os"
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
	mounted   map[string]string
	sb        []byte
	sbs       map[int64][]byte
	specs     map[string]string // fstab source → rdev
	startFail bool
	wrongDev  bool
	busy      bool
	calls     [][]string
}

func newMountHost() *mountHost {
	u := []byte{0x3f, 0x1c, 0x2a, 0x9e, 0x44, 0x01, 0x4b, 0x7a, 0x8c, 0x3d, 0x00, 0x11, 0x22, 0x33, 0x44, 0x55}
	return &mountHost{
		FakeHost: &FakeHost{}, fstab: "UUID=0a1b2c3d-0000-4000-8000-000000000001 / ext4 errors=remount-ro 0 1\n",
		dirs: map[string]bool{}, mounted: map[string]string{}, sb: superblock(ext4Magic, u), specs: map[string]string{},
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
func (h *mountHost) WriteFstab(t string) error  { h.fstab = t; h.writes++; return nil }
func (h *mountHost) MountPoint(p string) (bool, error) {
	if _, ok := h.mounted[p]; ok {
		return false, refuse(CodePolicy, p+" is already a mount point")
	}
	return !h.dirs[p], nil
}
func (h *mountHost) MakeDir(p string) error   { h.dirs[p] = true; return nil }
func (h *mountHost) RemoveDir(p string) error { delete(h.dirs, p); return nil }
func (h *mountHost) MountedAt(p string) (string, bool, error) {
	r, ok := h.mounted[p]
	return r, ok, nil
}
func (h *mountHost) SpecRdev(s string) (string, bool) { r, ok := h.specs[s]; return r, ok }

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
	case "start":
		if h.startFail {
			return 1, nil, nil
		}
		if h.wrongDev {
			h.mounted[path] = "8:99"
		} else {
			h.mounted[path] = "254:0"
		}
	case "stop":
		if !h.busy {
			delete(h.mounted, path)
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
	if h.fstab != before+ManagedLine("ext4", testFSUUID, "/mnt/data", false)+"\n" || !h.dirs["/mnt/data"] || h.mounted["/mnt/data"] != "254:0" {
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
		"mount point in use":         {func(h *mountHost, _ *Request) { h.mounted["/mnt/data"] = "8:1" }, CodePolicy},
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
// directory, and the result says so.
func TestMountRollsBack(t *testing.T) {
	for name, set := range map[string]func(*mountHost){
		"start fails":  func(h *mountHost) { h.startFail = true },
		"wrong device": func(h *mountHost) { h.wrongDev = true },
	} {
		h := newMountHost()
		set(h)
		before := h.fstab
		out := mountThenApply(t, h, mountReq())
		if out.Outcome != OutcomeFailed || !strings.Contains(out.Message, "/etc/fstab was restored") {
			t.Errorf("%s: %+v", name, out)
		}
		if h.fstab != before || h.dirs["/mnt/data"] {
			t.Errorf("%s: fstab %q dirs %v", name, h.fstab, h.dirs)
		}
		if _, ok := h.mounted["/mnt/data"]; ok {
			t.Errorf("%s: left mounted", name)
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
