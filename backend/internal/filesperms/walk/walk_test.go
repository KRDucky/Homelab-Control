// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package walk

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"homelab-control/backend/internal/filesperms"
)

func u32(v uint32) *uint32 { return &v }

func md(s string) *filesperms.Mode {
	m, err := filesperms.ParseMode(s)
	if err != nil {
		panic(err)
	}
	return &m
}

func mkfile(t *testing.T, p string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("x"), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
}

func modeOf(t *testing.T, p string) os.FileMode {
	t.Helper()
	fi, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode()
}

// fixture builds a labelled test tree (not captured from a host):
//
//	appdata/sonarr/config.xml (0600), appdata/sonarr/run.sh (0755),
//	appdata/sonarr/.env (0600), appdata/radarr/db/x (0644),
//	appdata/link -> <outside>/secret (symlink escape)
func fixture(t *testing.T) (root, outside string, e *Engine) {
	t.Helper()
	base := t.TempDir()
	root = filepath.Join(base, "jail")
	outside = filepath.Join(base, "outside")
	mkfile(t, filepath.Join(root, "appdata/sonarr/config.xml"), 0o600)
	mkfile(t, filepath.Join(root, "appdata/sonarr/run.sh"), 0o755)
	mkfile(t, filepath.Join(root, "appdata/sonarr/.env"), 0o600)
	mkfile(t, filepath.Join(root, "appdata/radarr/db/x"), 0o644)
	mkfile(t, filepath.Join(outside, "secret"), 0o600)
	if err := os.Symlink(filepath.Join(outside, "secret"), filepath.Join(root, "appdata/link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside), filepath.Join(root, "dirlink")); err != nil {
		t.Fatal(err)
	}
	e = New(func(id string) (string, bool) {
		if id == "data" {
			return root, true
		}
		return "", false
	})
	return root, outside, e
}

func me() (uint32, uint32) { return uint32(os.Getuid()), uint32(os.Getgid()) }

func TestScanThenApplyChangesModesKeepsExecAndSkipsSymlinks(t *testing.T) {
	root, outside, e := fixture(t)
	uid, gid := me()
	tg := filesperms.Target{Root: "data", Path: "appdata", UID: &uid, GID: &gid, DirMode: md("0750"), FileMode: md("0640"), Recursive: true, KeepPrivateFiles: true}
	res := e.Run(filesperms.Request{Version: filesperms.ProtocolVersion, Action: filesperms.ActionScan, Targets: []filesperms.Target{tg}})
	if res.Error != "" || len(res.Targets) != 1 {
		t.Fatalf("scan: %+v", res)
	}
	r := res.Targets[0]
	if r.Refused != "" || r.Kind != "directory" || r.State == "" {
		t.Fatalf("scan report: %+v", r)
	}
	if r.Skipped[filesperms.SkipSymlink] != 1 || r.Skipped[filesperms.SkipPrivateFile] != 1 {
		t.Fatalf("skips: %+v", r.Skipped)
	}
	if r.Change == 0 || len(r.Groups) != 2 {
		t.Fatalf("counts/groups: %+v", r)
	}
	// A scan changes nothing.
	if modeOf(t, filepath.Join(root, "appdata/radarr/db/x")).Perm() != 0o644 {
		t.Fatal("scan changed a mode")
	}
	tg.Expect = r.State
	res = e.Run(filesperms.Request{Version: filesperms.ProtocolVersion, Action: filesperms.ActionApply, Targets: []filesperms.Target{tg}})
	a := res.Targets[0]
	if a.Refused != "" || a.Failed != 0 || a.Partial || a.Changed != r.Change {
		t.Fatalf("apply: %+v (scan change %d)", a, r.Change)
	}
	for p, want := range map[string]os.FileMode{
		"appdata/sonarr/config.xml": 0o640, "appdata/sonarr/run.sh": 0o750, "appdata/radarr/db/x": 0o640,
		"appdata/sonarr/.env": 0o600, // private file untouched
	} {
		if got := modeOf(t, filepath.Join(root, p)).Perm(); got != want {
			t.Errorf("%s: mode %o, want %o", p, got, want)
		}
	}
	if got := modeOf(t, filepath.Join(root, "appdata/radarr")); got.Perm() != 0o750 || !got.IsDir() {
		t.Errorf("dir mode %v", got)
	}
	// The symlink target outside the root is never touched.
	if got := modeOf(t, filepath.Join(outside, "secret")).Perm(); got != 0o600 {
		t.Fatalf("followed a symlink out of the root: %o", got)
	}
	// A second scan finds nothing left to change.
	tg.Expect = ""
	res = e.Run(filesperms.Request{Version: filesperms.ProtocolVersion, Action: filesperms.ActionScan, Targets: []filesperms.Target{tg}})
	if res.Targets[0].Change != 0 {
		t.Fatalf("not idempotent: %+v", res.Targets[0])
	}
}

func TestSelectionThroughSymlinkRefused(t *testing.T) {
	_, outside, e := fixture(t)
	uid, _ := me()
	for _, p := range []string{"dirlink", "dirlink/secret", "appdata/link"} {
		res := e.Run(filesperms.Request{Version: filesperms.ProtocolVersion, Action: filesperms.ActionScan, Targets: []filesperms.Target{{Root: "data", Path: p, UID: &uid, FileMode: md("0644")}}})
		if res.Targets[0].Refused != filesperms.RefuseSymlink {
			t.Errorf("%s: %+v", p, res.Targets[0])
		}
	}
	if got := modeOf(t, filepath.Join(outside, "secret")).Perm(); got != 0o600 {
		t.Fatalf("outside changed: %o", got)
	}
}

func TestApplyRefusesChangedTarget(t *testing.T) {
	root, _, e := fixture(t)
	uid, _ := me()
	tg := filesperms.Target{Root: "data", Path: "appdata/sonarr", UID: &uid, DirMode: md("0750"), Recursive: true}
	scan := e.Run(filesperms.Request{Version: filesperms.ProtocolVersion, Action: filesperms.ActionScan, Targets: []filesperms.Target{tg}}).Targets[0]
	if err := os.Chmod(filepath.Join(root, "appdata/sonarr"), 0o700); err != nil {
		t.Fatal(err)
	}
	tg.Expect = scan.State
	a := e.Run(filesperms.Request{Version: filesperms.ProtocolVersion, Action: filesperms.ActionApply, Targets: []filesperms.Target{tg}}).Targets[0]
	if a.Refused != filesperms.RefuseStale || a.Changed != 0 {
		t.Fatalf("stale apply: %+v", a)
	}
}

func TestTooManyEntriesRefusedAtScan(t *testing.T) {
	_, _, e := fixture(t)
	e.maxEntries = 3
	uid, _ := me()
	r := e.Run(filesperms.Request{Version: filesperms.ProtocolVersion, Action: filesperms.ActionScan, Targets: []filesperms.Target{{Root: "data", Path: "appdata", UID: &uid, Recursive: true}}}).Targets[0]
	if r.Refused != filesperms.RefuseTooLarge {
		t.Fatalf("%+v", r)
	}
}

func TestProtectedPaths(t *testing.T) {
	for _, p := range []string{"/", "/etc", "/etc/ssh", "/usr/share", "/boot", "/proc/1", "/sys/x", "/dev/sda", "/var/lib/docker",
		"/var/lib/docker/volumes/x", "/home", "/home/alice", "/root", "/srv", "/mnt", "/var", "/var/lib", "/opt", "/media", "/tmp", "/var/tmp", "/run/docker", "/lost+found"} {
		if filesperms.Protected(p, false) == "" {
			t.Errorf("%s not protected", p)
		}
	}
	// A TRaSH style /data and folders inside shared parents are allowed.
	for _, p := range []string{"/srv/appdata", "/mnt/data/media", "/opt/stacks/app", "/var/lib/media", "/data", "/data/media", "/storage"} {
		if why := filesperms.Protected(p, true); why != "" {
			t.Errorf("%s refused: %s", p, why)
		}
	}
	// A recursive change may not contain a protected tree.
	if filesperms.Protected("/var/lib/x", true) != "" || filesperms.Protected("/var/lib/x", false) != "" {
		t.Error("/var/lib/x should be allowed")
	}
	e := New(func(string) (string, bool) { return "/usr", true })
	uid := uint32(1000)
	r := e.Run(filesperms.Request{Version: filesperms.ProtocolVersion, Action: filesperms.ActionScan, Targets: []filesperms.Target{{Root: "sys", Path: "share", UID: &uid}}}).Targets[0]
	if r.Refused != filesperms.RefuseProtected {
		t.Fatalf("/usr/share: %+v", r)
	}
	e = New(func(string) (string, bool) { return "/var/lib/docker", true })
	d := e.Run(filesperms.Request{Version: filesperms.ProtocolVersion, Action: filesperms.ActionMkdir, Dirs: []filesperms.DirSpec{{Root: "d", Path: "x", UID: 1000, GID: 1000, Mode: 0o750}}}).Dirs[0]
	if d.Refused != filesperms.RefuseProtected || d.Created != 0 {
		t.Fatalf("mkdir in /var/lib/docker: %+v", d)
	}
}

func TestModesAndValidation(t *testing.T) {
	for _, bad := range []string{"777", "0666", "4755", "12", "0x75", "07777"} {
		if _, err := filesperms.ParseMode(bad); err == nil {
			t.Errorf("mode %s accepted", bad)
		}
	}
	for _, good := range []string{"0750", "2775", "664", "0640", "1770"} {
		if _, err := filesperms.ParseMode(good); err != nil {
			t.Errorf("mode %s refused: %v", good, err)
		}
	}
	if filesperms.FileModeFor(0o640, 0o755) != 0o750 || filesperms.FileModeFor(0o664, 0o700) != 0o764 || filesperms.FileModeFor(0o640, 0o644) != 0o640 {
		t.Fatal("filesperms.FileModeFor")
	}
	if filesperms.ValidateDir(filesperms.DirSpec{Root: "data", Path: "x", UID: 0, GID: 100, Mode: 0o750}) == nil {
		t.Fatal("UID 0 directory accepted")
	}
	if filesperms.ValidateTarget(filesperms.Target{Root: "data", Path: "../x", UID: u32(1)}, false) == nil {
		t.Fatal("escape accepted")
	}
	if filesperms.ValidateTarget(filesperms.Target{Root: "data", Path: "/etc", UID: u32(1)}, false) == nil {
		t.Fatal("absolute accepted")
	}
	if filesperms.ValidateTarget(filesperms.Target{Root: "data", Path: "x"}, false) == nil {
		t.Fatal("empty change accepted")
	}
	if filesperms.ValidateTarget(filesperms.Target{Root: "data", Path: "x", UID: u32(1)}, true) == nil {
		t.Fatal("apply without scanned state accepted")
	}
	var m filesperms.Mode
	if json.Unmarshal([]byte(`"0777"`), &m) == nil {
		t.Fatal("JSON 0777 accepted")
	}
}

func TestMkdirCreatesMissingOnlyWithOwnerAndMode(t *testing.T) {
	root, _, e := fixture(t)
	uid, gid := me()
	if err := os.Chmod(filepath.Join(root, "appdata"), 0o711); err != nil {
		t.Fatal(err)
	}
	dirs := []filesperms.DirSpec{
		{Root: "data", Path: "appdata", UID: uid, GID: gid, Mode: 0o750},
		{Root: "data", Path: "media/data/torrents/tv", UID: uid, GID: gid, Mode: 0o2775},
		{Root: "data", Path: "dirlink/x", UID: uid, GID: gid, Mode: 0o750},
	}
	scan := e.Run(filesperms.Request{Version: filesperms.ProtocolVersion, Action: filesperms.ActionDirScan, Dirs: dirs})
	if !scan.Dirs[0].Exists || scan.Dirs[0].Matches || scan.Dirs[1].Missing != 4 || scan.Dirs[2].Refused != filesperms.RefuseSymlink {
		t.Fatalf("dirscan: %+v", scan.Dirs)
	}
	if _, err := os.Stat(filepath.Join(root, "media")); !os.IsNotExist(err) {
		t.Fatal("dirscan created something")
	}
	res := e.Run(filesperms.Request{Version: filesperms.ProtocolVersion, Action: filesperms.ActionMkdir, Dirs: dirs})
	if d := res.Dirs[0]; !d.Exists || d.Created != 0 || d.Mode != "0711" {
		t.Fatalf("existing dir changed: %+v", d)
	}
	if got := modeOf(t, filepath.Join(root, "appdata")).Perm(); got != 0o711 {
		t.Fatalf("existing dir mode changed: %o", got)
	}
	d := res.Dirs[1]
	if d.Created != 4 || !d.Verified || d.Failed || d.Mode != "2775" {
		t.Fatalf("created: %+v", d)
	}
	for _, p := range []string{"media", "media/data", "media/data/torrents", "media/data/torrents/tv"} {
		fi := modeOf(t, filepath.Join(root, p))
		if fi&os.ModeSetgid == 0 || fi.Perm() != 0o775 {
			t.Errorf("%s: %v", p, fi)
		}
		st := fi
		_ = st
		info, _ := os.Lstat(filepath.Join(root, p))
		if s := info.Sys().(*syscall.Stat_t); s.Uid != uid || s.Gid != gid {
			t.Errorf("%s owner %d:%d", p, s.Uid, s.Gid)
		}
	}
	if res.Dirs[2].Refused != filesperms.RefuseSymlink || res.Dirs[2].Created != 0 {
		t.Fatalf("symlink parent: %+v", res.Dirs[2])
	}
}

func TestUnknownRootAndBadRequest(t *testing.T) {
	_, _, e := fixture(t)
	uid := uint32(1)
	if r := e.Run(filesperms.Request{Version: filesperms.ProtocolVersion, Action: filesperms.ActionScan, Targets: []filesperms.Target{{Root: "nope", Path: "x", UID: &uid}}}); r.Targets[0].Refused != filesperms.RefuseUnknownRoot {
		t.Fatalf("%+v", r)
	}
	if r := e.Run(filesperms.Request{Version: 2, Action: filesperms.ActionScan}); r.Error == "" {
		t.Fatal("version accepted")
	}
	if r := e.Run(filesperms.Request{Version: filesperms.ProtocolVersion, Action: "chmod-all"}); !strings.Contains(r.Error, "unknown") {
		t.Fatalf("%+v", r)
	}
}

func TestHardLinkAfterReview(t *testing.T) {
	root, outside, e := fixture(t)
	file := "appdata/sonarr/config.xml"
	run := func(target filesperms.Target, action string) filesperms.TargetReport {
		res := e.Run(filesperms.Request{Version: filesperms.ProtocolVersion, Action: action, Targets: []filesperms.Target{target}})
		if len(res.Targets) != 1 {
			t.Fatalf("response: %+v", res)
		}
		return res.Targets[0]
	}
	direct := filesperms.Target{Root: "data", Path: file, FileMode: md("0644")}
	tree := filesperms.Target{Root: "data", Path: "appdata", Recursive: true, FileMode: md("0644")}
	direct.Expect = run(direct, filesperms.ActionScan).State
	tree.Expect = run(tree, filesperms.ActionScan).State
	alias := filepath.Join(outside, "alias")
	if err := os.Link(filepath.Join(root, file), alias); err != nil {
		t.Fatal(err)
	}
	if got := run(direct, filesperms.ActionApply); got.Refused != filesperms.RefuseHardlink {
		t.Fatal(got)
	}
	if got := run(tree, filesperms.ActionApply); got.Skipped[filesperms.SkipHardlink] != 1 {
		t.Fatal(got)
	}
	if modeOf(t, alias).Perm() != 0600 {
		t.Fatal("changed file outside root")
	}
}

// HC-013 F-1: the walker uses package syscall only (the helper runs as root,
// ADR 0006). Its local O_PATH stat must not follow a final symlink, and the
// dev_t split must match the kernel's (/dev/null is 1:3).
func TestStdlibSyscallShims(t *testing.T) {
	dir := t.TempDir()
	if err := os.Symlink("/nonexistent-target", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	dfd, err := syscall.Open(dir, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(dfd)
	var st syscall.Stat_t
	if err := lstatAt(dfd, "link", &st); err != nil || st.Mode&syscall.S_IFMT != syscall.S_IFLNK {
		t.Fatalf("lstatAt followed or failed on a symlink: mode %o, %v", st.Mode, err)
	}
	fd, err := statEntry(dfd, "link", &st)
	if err != nil || st.Mode&syscall.S_IFMT != syscall.S_IFLNK {
		t.Fatalf("statEntry followed or failed on a symlink: mode %o, %v", st.Mode, err)
	}
	syscall.Close(fd)
	if err := lstatAt(dfd, "missing", &st); err != syscall.ENOENT {
		t.Fatalf("lstatAt missing: %v", err)
	}
	if fd, err := statEntry(dfd, "missing", &st); err != syscall.ENOENT || fd != -1 {
		t.Fatalf("statEntry missing: %d %v", fd, err)
	}
	if err := syscall.Stat("/dev/null", &st); err != nil {
		t.Skip("no /dev/null:", err)
	}
	if got := devString(uint64(st.Rdev)); got != "1:3" {
		t.Fatalf("devString(/dev/null) = %s, want 1:3", got)
	}
	// glibc's makedev layout: major 0xabcde, minor 0x12345678.
	if d := uint64(0xab123456cde78); major(d) != 0xabcde || minor(d) != 0x12345678 {
		t.Fatalf("major/minor(%#x) = %#x/%#x", d, major(d), minor(d))
	}
}

// BenchmarkScanTree scans 2,000 files in 40 directories (the per-entry
// no-follow stat is the hot path).
func BenchmarkScanTree(b *testing.B) {
	root := b.TempDir()
	for d := 0; d < 40; d++ {
		dir := filepath.Join(root, "tree", "d"+strconv.Itoa(d))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			b.Fatal(err)
		}
		for f := 0; f < 50; f++ {
			if err := os.WriteFile(filepath.Join(dir, "f"+strconv.Itoa(f)), nil, 0o644); err != nil {
				b.Fatal(err)
			}
		}
	}
	e := New(func(id string) (string, bool) { return root, id == "data" })
	uid, gid := me()
	tg := filesperms.Target{Root: "data", Path: "tree", UID: &uid, GID: &gid, DirMode: md("0750"), FileMode: md("0640"), Recursive: true}
	b.ResetTimer()
	for b.Loop() {
		if res := e.Run(filesperms.Request{Version: filesperms.ProtocolVersion, Action: filesperms.ActionScan, Targets: []filesperms.Target{tg}}); res.Error != "" {
			b.Fatal(res.Error)
		}
	}
}
