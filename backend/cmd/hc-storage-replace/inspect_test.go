// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// disk lays out a fake /dev/<kname> of size bytes and its sysfs directory.
func disk(t *testing.T, size int64, parts, holders []string) {
	t.Helper()
	devRoot, sysBlock = t.TempDir(), t.TempDir()
	f, err := os.Create(filepath.Join(devRoot, "vdx"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
	f.Close()
	base := filepath.Join(sysBlock, "vdx")
	for _, p := range parts {
		os.MkdirAll(filepath.Join(base, p), 0o755)
		os.WriteFile(filepath.Join(base, p, "partition"), []byte("1\n"), 0o644)
	}
	os.MkdirAll(filepath.Join(base, "holders"), 0o755)
	for _, h := range holders {
		os.MkdirAll(filepath.Join(base, "holders", h), 0o755)
	}
	os.MkdirAll(filepath.Join(base, "queue"), 0o755) // not a partition
}

func wipefs(out string, code int) func(context.Context, []string) (int, string, error) {
	return func(_ context.Context, argv []string) (int, string, error) {
		if !reflect.DeepEqual(argv, []string{"wipefs", "--no-act", "--json", filepath.Join(devRoot, "vdx")}) {
			return -1, "", os.ErrInvalid
		}
		return code, out, nil
	}
}

func TestInspectDiskReadsTheDiskItself(t *testing.T) {
	disk(t, 4<<20, nil, nil)
	if ev := inspectDisk(context.Background(), "vdx", wipefs("", 0)); ev.Err != "" || ev.Busy || ev.DataAtEnds || ev.Signatures != nil || ev.Partitions != nil || ev.Holders != nil {
		t.Fatalf("blank disk: %+v", ev)
	}

	// An md 1.0 superblock sits at the end of the disk; lsblk may not show it.
	disk(t, 4<<20, []string{"vdx1"}, []string{"md127"})
	f, _ := os.OpenFile(filepath.Join(devRoot, "vdx"), os.O_WRONLY, 0)
	f.WriteAt([]byte{0xfc, 0x4e, 0x2b, 0xa9}, 4<<20-8192)
	f.Close()
	ev := inspectDisk(context.Background(), "vdx", wipefs(`{"signatures":[{"device":"vdx","offset":"0x3fe000","type":"linux_raid_member","uuid":"a","label":null}]}`, 0))
	if !ev.DataAtEnds || ev.Err != "" || !reflect.DeepEqual(ev.Signatures, []string{"linux_raid_member@0x3fe000"}) ||
		!reflect.DeepEqual(ev.Partitions, []string{"vdx1"}) || !reflect.DeepEqual(ev.Holders, []string{"md127"}) {
		t.Fatalf("used disk: %+v", ev)
	}

	disk(t, 4<<20, nil, nil)
	for name, run := range map[string]func(context.Context, []string) (int, string, error){
		"wipefs failed": wipefs("", 1), "wipefs garbage": wipefs("{", 0),
	} {
		if ev := inspectDisk(context.Background(), "vdx", run); ev.Err == "" {
			t.Errorf("%s must leave the disk uncertified: %+v", name, ev)
		}
	}
	for _, k := range []string{"../etc/passwd", "absent"} {
		if ev := inspectDisk(context.Background(), k, wipefs("", 0)); ev.Err == "" {
			t.Errorf("%s: %+v", k, ev)
		}
	}
}
