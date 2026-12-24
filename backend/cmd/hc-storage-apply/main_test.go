// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"homelab-control/backend/internal/storageapply"
	"homelab-control/backend/internal/storagecap"
)

type noHost struct {
	storageapply.NoMountFS
	ran int
}

func (noHost) DevExists(string) (bool, error) { return false, nil }
func (noHost) Inspect(string) (storageapply.DeviceFact, error) {
	return storageapply.DeviceFact{BlockDevice: true, Rdev: "254:0", Identities: []string{"wwn:5000cca252c8d2a1"}}, nil
}
func (noHost) Geometry(string) (uint64, uint64, error) { return 512, 8 << 20, nil }
func (noHost) Tooling(kind string) storagecap.Tooling {
	if t := storageapply.MkfsTool(kind); t != "" {
		kind = t
	}
	return storagecap.Tooling{Family: "debian", Required: []storagecap.ToolItem{{ID: kind, Installed: true}}}
}
func (h *noHost) Pin(string, string, []string) (*os.File, error) { return os.Open(os.DevNull) }

func (h *noHost) Run(context.Context, []string, []byte, time.Duration, *os.File) (int, []byte, error) {
	h.ran++
	return 0, nil, nil
}

func TestServeFraming(t *testing.T) {
	lockPath = filepath.Join(t.TempDir(), "write.lock")
	h := &noHost{}
	req := `{"version":1,"mode":"review","kind":"fs.mkfs.ext4","device":{"by_id":"/dev/disk/by-id/wwn-0x5000cca252c8d2a1","identity_kind":"wwn","identity_value":"naa.5000cca252c8d2a1"}}`
	var out bytes.Buffer
	if err := serve(context.Background(), strings.NewReader(req), &out, h); err != nil {
		t.Fatal(err)
	}
	var res storageapply.Result
	if err := json.Unmarshal(out.Bytes(), &res); err != nil || res.Digest == "" || res.Version != storageapply.ProtocolVersion || h.ran != 0 {
		t.Fatalf("%v %+v ran %d", err, res, h.ran)
	}
	for name, body := range map[string]string{
		"unknown field": `{"version":1,"mode":"review","argv":["sh"]}`,
		"not json":      `run sfdisk`,
		"too large":     `{"version":1,"x":"` + strings.Repeat("a", maxRequestBytes) + `"}`,
	} {
		out.Reset()
		if err := serve(context.Background(), strings.NewReader(body), &out, h); err == nil || out.Len() != 0 {
			t.Errorf("%s: accepted (%q)", name, out.String())
		}
	}
	if h.ran != 0 {
		t.Fatal("ran a command")
	}
}

// The exec site refuses argv outside the grammar and stdin for commands that
// take none, before resolving any binary.
func TestRunRefusesBeforeExec(t *testing.T) {
	dev, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer dev.Close()
	for _, c := range []struct {
		argv  []string
		stdin []byte
	}{
		{[]string{"sh", "-c", "true"}, nil},
		{[]string{"mkfs.ext4", "-F", "--", "/dev/disk/by-id/wwn-0x5000cca252c8d2a1"}, nil},
		{[]string{"mkfs.ext4", "-q", "--", "/dev/disk/by-id/wwn-0x5000cca252c8d2a1"}, []byte("y\n")},
		{[]string{"sfdisk", "--json", "--", "/dev/disk/by-id/wwn-0x5000cca252c8d2a1"}, []byte("label: gpt\n")},
	} {
		if code, _, err := run(context.Background(), c.argv, c.stdin, time.Second, dev); err == nil || code != -1 || !strings.HasPrefix(err.Error(), "refused") {
			t.Errorf("%v: %d %v", c.argv, code, err)
		}
	}
	// systemctl never gets a device.
	if code, _, err := run(context.Background(), []string{"systemctl", "daemon-reload"}, nil, time.Second, dev); err == nil || code != -1 || err.Error() != "refused: this command takes no device" {
		t.Errorf("systemctl with a device: %d %v", code, err)
	}
	// C-3-1: a command in the grammar still needs the pinned device.
	argv := []string{"mkfs.ext4", "-q", "--", "/dev/disk/by-id/wwn-0x5000cca252c8d2a1"}
	if code, _, err := run(context.Background(), argv, nil, time.Second, nil); err == nil || code != -1 || err.Error() != "refused: no pinned device" {
		t.Errorf("no pinned device: %d %v", code, err)
	}
}

func TestJournalTextIsOneBoundedLine(t *testing.T) {
	got := journalText([]byte("  raid6: target missing\n\x1b[31mRun `lvcreate --help'\x00\n"))
	if got != "raid6: target missing | [31mRun `lvcreate --help'" {
		t.Errorf("%q", got)
	}
}

// Codex review of #239, finding 3: the child writes the pinned device as
// /dev/fd/3, never the by-id path, and inherits exactly that file.
func TestCommandWritesThePinnedDevice(t *testing.T) {
	dev, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer dev.Close()
	byID := "/dev/disk/by-id/wwn-0x5000cca252c8d2a1"
	for _, argv := range [][]string{
		{"mkfs.ext4", "-q", "--", byID},
		{"sfdisk", "--wipe=always", "--wipe-partitions=always", "--", byID},
		{"sfdisk", "--json", "--", byID},
	} {
		args, err := childArgs(argv, dev)
		if err != nil {
			t.Fatalf("%v: %v", argv, err)
		}
		cmd := command(context.Background(), "/usr/sbin/"+argv[0], args, nil, dev)
		want := append([]string{"/usr/sbin/" + argv[0]}, argv[1:len(argv)-1]...)
		want = append(want, "/dev/fd/3")
		if !slices.Equal(cmd.Args, want) {
			t.Errorf("args %q, want %q", cmd.Args, want)
		}
		if len(cmd.ExtraFiles) != 1 || cmd.ExtraFiles[0] != dev {
			t.Errorf("%v: extra files %v", argv, cmd.ExtraFiles)
		}
		if !slices.Equal(cmd.Env, []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}) {
			t.Errorf("env %q", cmd.Env)
		}
		for _, a := range cmd.Args {
			if strings.Contains(a, "by-id") {
				t.Errorf("by-id path reached the child: %q", cmd.Args)
			}
		}
	}
}
