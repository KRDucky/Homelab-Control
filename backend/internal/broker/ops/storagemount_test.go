// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package ops

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"homelab-control/backend/internal/broker/proto"
	. "homelab-control/backend/internal/broker/types"
	"homelab-control/backend/internal/storageapply"
)

// memMounts is an in-memory /etc/fstab, mount table and systemd for the
// broker mount ops, driven through the real helper logic.
type memMounts struct {
	fstab   string
	blank   bool // no filesystem signature at all (a new disk)
	mounted map[string]storageapply.MountState
	dirs    map[string]bool
	calls   []string
}

func newMemMounts() *memMounts {
	return &memMounts{fstab: "UUID=0a1b2c3d-0000-4000-8000-000000000001 / ext4 errors=remount-ro 0 1\n",
		mounted: map[string]storageapply.MountState{}, dirs: map[string]bool{}}
}

func (m *memMounts) Superblock(_ string, off int64) ([]byte, error) {
	sb := make([]byte, 1024)
	if off != 1024 || m.blank {
		return sb, nil // only the ext4 superblock carries a signature here
	}
	binary.LittleEndian.PutUint16(sb[0x38:], 0xEF53)
	copy(sb[0x68:], []byte{0x3f, 0x1c, 0x2a, 0x9e, 0x44, 0x01, 0x4b, 0x7a, 0x8c, 0x3d, 0, 0x11, 0x22, 0x33, 0x44, 0x55})
	return sb, nil
}
func (m *memMounts) ReadFstab() (string, error)        { return m.fstab, nil }
func (m *memMounts) WriteFstab(_, t string) error      { m.fstab = t; return nil }
func (m *memMounts) MountPoint(p string) (bool, error) { return !m.dirs[p], nil }
func (m *memMounts) MakeDir(p string) error            { m.dirs[p] = true; return nil }
func (m *memMounts) RemoveDir(p string) error          { delete(m.dirs, p); return nil }
func (m *memMounts) MountedAt(p string) (storageapply.MountState, bool, error) {
	r, ok := m.mounted[p]
	return r, ok, nil
}

// SpecRdev: the test filesystem's UUID and the managed line lead to the
// test disk.
func (m *memMounts) SpecRdev(spec string) (string, bool) {
	if strings.EqualFold(spec, "UUID=3f1c2a9e-4401-4b7a-8c3d-001122334455") {
		return readyFact().Rdev, true
	}
	return "", false
}

func (m *memMounts) systemctl(argv []string) int {
	m.calls = append(m.calls, strings.Join(argv[1:], " "))
	switch argv[1] {
	case "start":
		st := storageapply.MountState{Rdev: readyFact().Rdev}
		for _, l := range strings.Split(m.fstab, "\n") {
			if f := strings.Fields(l); len(f) >= 4 && f[1] == "/mnt/data" {
				st.FSType, st.ReadOnly = f[2], strings.Contains(","+f[3]+",", ",ro,")
			}
		}
		m.mounted["/mnt/data"] = st
	case "stop":
		delete(m.mounted, "/mnt/data")
	}
	return 0
}

func mountRaw(path, token string) json.RawMessage {
	b, _ := json.Marshal(mountArgs{ByID: ext4TestByID, IdentityKind: "wwn", IdentityValue: ext4TestWWN, Path: path, Confirm: []string{"mount"}, Token: token})
	return b
}

func unmountRaw(path, token string) json.RawMessage {
	b, _ := json.Marshal(unmountArgs{Path: path, Confirm: []string{"unmount"}, Token: token})
	return b
}

func TestMountAndUnmountThroughTheHelper(t *testing.T) {
	e := newApplyEnv(t)
	m := newMemMounts()
	e.host.MountFS = m
	got, err := storageMountPlan(context.Background(), e.env, mountRaw("/mnt/data", ""))
	if err != nil {
		t.Fatal(err)
	}
	plan := got.(StorageMountPlan)
	if plan.Risk != RiskDisruptive || !plan.StepUpRequired || plan.MountUnit != "mnt-data.mount" || plan.Path != "/mnt/data" ||
		plan.FSUUID != "3f1c2a9e-4401-4b7a-8c3d-001122334455" || plan.FSType != "ext4" || !strings.HasSuffix(plan.FstabLine, ",x-homelab-control 0 2") {
		t.Fatalf("plan: %+v", plan)
	}
	if strings.Contains(m.fstab, "/mnt/data") || len(m.calls) != 0 {
		t.Fatal("the plan changed something")
	}
	got, err = storageMountApply(context.Background(), e.env, mountRaw("/mnt/data", plan.Token))
	if err != nil {
		t.Fatal(err)
	}
	if out := got.(StorageMountOutcome); out.Outcome != OutcomeSucceeded || out.Action != "mount" {
		t.Fatalf("apply: %+v", out)
	}
	if !strings.Contains(m.fstab, plan.FstabLine+"\n") || m.mounted["/mnt/data"].Rdev == "" {
		t.Fatalf("fstab %q mounted %v", m.fstab, m.mounted)
	}
	if e.host.ran() != 0 {
		t.Error("a mount ran a disk command")
	}

	// The same token cannot be used twice.
	if _, err := storageMountApply(context.Background(), e.env, mountRaw("/mnt/data", plan.Token)); errCodeOf(err) != proto.CodeInvalidToken {
		t.Errorf("token reuse: %v", err)
	}

	got, err = storageUnmountPlan(context.Background(), e.env, unmountRaw("/mnt/data", ""))
	if err != nil {
		t.Fatal(err)
	}
	up := got.(StorageMountPlan)
	if up.Action != "unmount" || up.FstabLine != plan.FstabLine {
		t.Fatalf("unmount plan: %+v", up)
	}
	got, err = storageUnmountApply(context.Background(), e.env, unmountRaw("/mnt/data", up.Token))
	if err != nil {
		t.Fatal(err)
	}
	if out := got.(StorageMountOutcome); out.Outcome != OutcomeSucceeded || strings.Contains(m.fstab, "/mnt/data") || len(m.mounted) != 0 {
		t.Fatalf("unmount: %+v fstab %q", out, m.fstab)
	}
}

func TestMountArgsAreChecked(t *testing.T) {
	e := newApplyEnv(t)
	e.host.MountFS = newMemMounts()
	for name, raw := range map[string]json.RawMessage{
		"path outside /mnt and /srv": mountRaw("/etc/x", ""),
		"dot dot":                    mountRaw("/mnt/../etc", ""),
		"token on plan":              mountRaw("/mnt/data", "tok"),
		"wrong confirm": func() json.RawMessage {
			b, _ := json.Marshal(mountArgs{ByID: ext4TestByID, IdentityKind: "wwn", IdentityValue: ext4TestWWN, Path: "/mnt/data", Confirm: []string{"format"}})
			return b
		}(),
		"weak identity": func() json.RawMessage {
			b, _ := json.Marshal(mountArgs{ByID: ext4TestByID, IdentityKind: "path", IdentityValue: "x", Path: "/mnt/data", Confirm: []string{"mount"}})
			return b
		}(),
	} {
		if _, err := storageMountPlan(context.Background(), e.env, raw); errCodeOf(err) != proto.CodeBadRequest {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := storageUnmountPlan(context.Background(), e.env, unmountRaw("/home/x", "")); errCodeOf(err) != proto.CodeBadRequest {
		t.Errorf("unmount outside /mnt: %v", err)
	}
	if e.calls != 0 {
		t.Errorf("the helper was asked %d times", e.calls)
	}
	if got := mountAuditArgs(mountRaw("/mnt/data", "")); got != "path=/mnt/data" {
		t.Errorf("audit %q", got)
	}
	if got := mountAuditArgs(mountRaw("/etc/shadow", "")); got != "invalid args" {
		t.Errorf("audit of a bad path %q", got)
	}
}

func TestUnmountNeedsStepUp(t *testing.T) {
	e := newApplyEnv(t)
	m := newMemMounts()
	e.host.MountFS = m
	m.fstab += storageapply.ManagedLine("ext4", "3f1c2a9e-4401-4b7a-8c3d-001122334455", "/mnt/data", false) + "\n"
	m.mounted["/mnt/data"] = storageapply.MountState{Rdev: readyFact().Rdev, FSType: "ext4"}
	got, err := storageUnmountPlan(context.Background(), e.env, unmountRaw("/mnt/data", ""))
	if err != nil {
		t.Fatal(err)
	}
	e.env.Actor.StepUpAt = 0
	if _, err := storageUnmountApply(context.Background(), e.env, unmountRaw("/mnt/data", got.(StorageMountPlan).Token)); errCodeOf(err) != proto.CodeStepUpRequired {
		t.Fatalf("no step-up: %v", err)
	}
	if len(m.calls) != 0 || !strings.Contains(m.fstab, "/mnt/data") {
		t.Error("changed without step-up")
	}
}

func errCodeOf(err error) string {
	var pe *proto.Error
	if errors.As(err, &pe) {
		return pe.Code
	}
	return ""
}
