// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package storageapply

import (
	"encoding/binary"
	"strings"
	"testing"
)

func TestValidMountPath(t *testing.T) {
	for _, p := range []string{"/mnt/data", "/srv/media-disk_01", "/mnt/a/b/c", "/mnt/disk.2"} {
		if !ValidMountPath(p) {
			t.Errorf("refused %q", p)
		}
	}
	for _, p := range []string{"", "/", "/mnt", "/mnt/", "/home/x", "/etc/x", "/mnt/../etc", "/mnt/./x", "/mnt/a/b/c/d",
		"/mnt/.hidden", "/mnt/-x", "/mnt/a b", "/mnt//x", "mnt/x", "/mnt/x/", "/srv/x\n", "/mnt/" + strings.Repeat("a", 65)} {
		if ValidMountPath(p) {
			t.Errorf("accepted %q", p)
		}
	}
}

// Expected names are systemd-escape --path --suffix=mount output (systemd 258).
func TestMountUnitMatchesSystemdEscape(t *testing.T) {
	for in, want := range map[string]string{
		"/mnt/data":          "mnt-data.mount",
		"/srv/media-disk_01": `srv-media\x2ddisk_01.mount`,
		"/mnt/a.b/c-d/e:f":   `mnt-a.b-c\x2dd-e:f.mount`,
		"/mnt/X9":            "mnt-X9.mount",
	} {
		if got := MountUnit(in); got != want {
			t.Errorf("%s: %s, systemd-escape gives %s", in, got, want)
		}
		if !mountUnitRE.MatchString(MountUnit(in)) && !strings.Contains(in, ":") {
			t.Errorf("%s: unit %s outside the grammar", in, MountUnit(in))
		}
	}
	for _, bad := range []string{"etc.mount", "mnt-x.service", "mnt-$(x).mount", "-.mount", "mnt.mount", "mnt-x.mount\n"} {
		if mountUnitRE.MatchString(bad) {
			t.Errorf("grammar accepts %q", bad)
		}
	}
}

func superblock(magic uint16, uuid []byte) []byte {
	sb := make([]byte, superblockSize)
	binary.LittleEndian.PutUint16(sb[0x38:], magic)
	copy(sb[0x68:], uuid)
	return sb
}

func TestExt4UUID(t *testing.T) {
	u := []byte{0x3f, 0x1c, 0x2a, 0x9e, 0x44, 0x01, 0x4b, 0x7a, 0x8c, 0x3d, 0x00, 0x11, 0x22, 0x33, 0x44, 0x55}
	got, err := Ext4UUID(superblock(ext4Magic, u))
	if err != nil || got != "3f1c2a9e-4401-4b7a-8c3d-001122334455" {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := Ext4UUID(superblock(0x1234, u)); err == nil {
		t.Error("accepted a non-ext4 superblock")
	}
	if _, err := Ext4UUID(superblock(ext4Magic, make([]byte, 16))); err == nil {
		t.Error("accepted a zero UUID")
	}
	if _, err := Ext4UUID(make([]byte, 100)); err == nil {
		t.Error("accepted a short read")
	}
}

const sampleFstab = `# /etc/fstab: static file system information.
UUID=0a1b2c3d-0000-4000-8000-000000000001 / ext4 errors=remount-ro 0 1
/dev/disk/by-uuid/0a1b2c3d-0000-4000-8000-000000000002 /boot/efi vfat umask=0077 0 1
/swapfile none swap sw 0 0
LABEL=media /srv/my\040media ext4 defaults 0 2
UUID=3f1c2a9e-4401-4b7a-8c3d-001122334455 /mnt/data ext4 defaults,nofail,x-systemd.device-timeout=10s,x-homelab-control 0 2
`

func TestParseFstab(t *testing.T) {
	e, err := ParseFstab(sampleFstab)
	if err != nil || len(e) != 5 {
		t.Fatalf("%d entries, %v", len(e), err)
	}
	if e[3].File != "/srv/my media" || e[3].Line != 5 || e[3].Managed() {
		t.Errorf("escaped entry: %+v", e[3])
	}
	if !e[4].Managed() || e[4].Type != "ext4" {
		t.Errorf("managed entry: %+v", e[4])
	}
	if _, err := ParseFstab("lonely\n"); err == nil {
		t.Error("read a one-field line")
	}
}

func TestManagedLineAndAppend(t *testing.T) {
	line := ManagedLine("ext4", "3f1c2a9e-4401-4b7a-8c3d-001122334455", "/mnt/data", true)
	if line != "UUID=3f1c2a9e-4401-4b7a-8c3d-001122334455 /mnt/data ext4 defaults,nofail,x-systemd.device-timeout=10s,x-homelab-control,ro 0 2" {
		t.Fatal(line)
	}
	if got := AppendLine("a b c\n", line); got != "a b c\n"+line+"\n" {
		t.Errorf("append: %q", got)
	}
	if got := AppendLine("a b c", line); got != "a b c\n"+line+"\n" {
		t.Errorf("append without newline: %q", got)
	}
}

func TestRemoveManaged(t *testing.T) {
	out, removed, err := RemoveManaged(sampleFstab, "/mnt/data")
	if err != nil || !strings.Contains(removed, "/mnt/data") || strings.Contains(out, "/mnt/data") {
		t.Fatalf("%v %q", err, removed)
	}
	if !strings.Contains(out, "/srv/my\\040media") || strings.Count(out, "\n") != strings.Count(sampleFstab, "\n")-1 {
		t.Errorf("other lines changed:\n%s", out)
	}
	if _, _, err := RemoveManaged(sampleFstab, "/srv/my media"); RefusalCode(err) != CodePolicy {
		t.Errorf("foreign line: %v", err)
	}
	if _, _, err := RemoveManaged(sampleFstab, "/mnt/none"); RefusalCode(err) != CodeConflict {
		t.Errorf("missing line: %v", err)
	}
	twice := AppendLine(sampleFstab, ManagedLine("ext4", "3f1c2a9e-4401-4b7a-8c3d-001122334455", "/mnt/data", false))
	if _, _, err := RemoveManaged(twice, "/mnt/data"); RefusalCode(err) != CodePolicy {
		t.Errorf("two lines: %v", err)
	}
}
