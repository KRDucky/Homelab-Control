// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package hostinfo

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

// Keep the latest result live for inuse_space profiles, like the overview cache.
var mountResult []MountEntry

func BenchmarkParseMounts(b *testing.B) {
	for _, n := range []int{0, 2048} {
		b.Run(fmt.Sprintf("option_bytes_%d", n), func(b *testing.B) {
			var table strings.Builder
			padding := strings.Repeat("x", n)
			for i := range 1024 {
				fmt.Fprintf(&table, "pool/data%d /srv/data%d zfs rw,context=%s,noatime 0 0\n", i, i, padding)
			}
			raw := []byte(table.String())
			b.SetBytes(int64(len(raw)))
			b.ReportAllocs()
			for b.Loop() {
				mountResult = ParseMounts(raw)
			}
			if len(mountResult) != 1024 {
				b.Fatal("mounts lost")
			}
		})
	}
}

func TestMountLongOptions(t *testing.T) {
	// Synthetic container host. A long options field must not hide later mounts.
	raw := []byte("pool/data /data zfs rw,context=" + strings.Repeat("a", 70<<10) + ",ro 0 0\n" +
		"malformed line\n" +
		"/dev/mapper/demo /with\\040space ext4 rw,errors=remount-ro,rofoo 0 0\n")
	got := ParseMounts(raw)
	clear(raw)
	if len(got) != 2 || got[0] != (MountEntry{"pool/data", "/data", "zfs", true}) ||
		got[1] != (MountEntry{"/dev/mapper/demo", "/with space", "ext4", false}) {
		t.Fatalf("unexpected mounts: %+v", got)
	}
}

func TestMountManyOptions(t *testing.T) {
	// Exercise the end of a long comma-separated list.
	short := []byte("dev /mnt ext4 rw 0 0\n")
	long := bytes.Replace(short, []byte("rw"), bytes.Repeat([]byte("rw,"), 12000), 1)
	long = bytes.Replace(long, []byte(" 0 0"), []byte("ro 0 0"), 1)
	if got := ParseMounts(long); len(got) != 1 || !got[0].ReadOnly {
		t.Fatal("missed final ro flag")
	}
}
