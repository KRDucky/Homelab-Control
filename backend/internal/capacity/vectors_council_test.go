// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package capacity

import (
	"errors"
	"fmt"
	"testing"
)

// Council test vectors (task C-2). Each case is an independent (input,
// expected) pair derived from a cited authoritative source, not from the
// implementation. Sources: zpoolconcepts(7), md(4), the Btrfs RAID profile
// documentation, snapraid(8), and lvmraid(7) for the LVM RAID5/6 extent
// counts of docs/storage/council/deepseek-C-2.md (TestCouncilLVMVectors).

func tib(v uint64) uint64 { return v << 40 }
func gib(v uint64) uint64 { return v << 30 }

func vecGroup(p Profile, sizes ...uint64) Group {
	g := Group{Profile: p}
	for i, s := range sizes {
		g.Drives = append(g.Drives, Drive{ID: fmt.Sprintf("c2-%d", i), Bytes: s})
	}
	return g
}

// vecSnap builds a SnapRAID group: every parity entry follows the data
// entries and is marked dedicated parity.
func vecSnap(data, parity []uint64) Group {
	g := Group{Profile: SnapRAID}
	for i, s := range data {
		g.Drives = append(g.Drives, Drive{ID: fmt.Sprintf("d%d", i), Bytes: s})
	}
	for i, s := range parity {
		g.Drives = append(g.Drives, Drive{ID: fmt.Sprintf("p%d", i), Bytes: s, Parity: true})
	}
	return g
}

func TestCouncilVectors(t *testing.T) {
	cases := []struct {
		name     string
		group    Group
		source   string
		want     Capacity
		failures int
	}{
		// --- ZFS RAIDZ (zpoolconcepts(7): "(N-P)*X" parity model) ---
		{
			name:   "raidz1 mixed smallest limits",
			group:  vecGroup(RAIDZ1, tib(4), tib(8), tib(8), tib(12), tib(12)),
			source: "zpoolconcepts(7): raidz1, (N-P)*X",
			want:   Capacity{tib(44), tib(16), tib(4), tib(24)}, failures: 1,
		},
		{
			name:   "raidz2 mixed smallest limits",
			group:  vecGroup(RAIDZ2, tib(2), tib(2), tib(2), tib(6), tib(6), tib(10)),
			source: "zpoolconcepts(7): raidz2, (N-P)*X",
			want:   Capacity{tib(28), tib(8), tib(4), tib(16)}, failures: 2,
		},
		{
			name:   "raidz3 mixed smallest limits",
			group:  vecGroup(RAIDZ3, tib(3), tib(3), tib(3), tib(3), tib(3), tib(9), tib(9)),
			source: "zpoolconcepts(7): raidz3, (N-P)*X",
			want:   Capacity{tib(33), tib(12), tib(9), tib(12)}, failures: 3,
		},
		// --- Linux md (md(4): parity levels and "extra space is wasted") ---
		{
			name:   "md raid5 mixed sizes",
			group:  vecGroup(MDRAID5, gib(500), gib(1000), gib(1000), gib(1500)),
			source: "md(4): RAID5, smallest device limits the array",
			want:   Capacity{gib(4000), gib(1500), gib(500), gib(2000)}, failures: 1,
		},
		{
			name:   "md raid6 mixed sizes",
			group:  vecGroup(MDRAID6, tib(1), tib(2), tib(2), tib(2), tib(3)),
			source: "md(4): RAID6, N+2 drives store N drives of data",
			want:   Capacity{tib(10), tib(3), tib(2), tib(5)}, failures: 2,
		},
		{
			name:   "md raid10 near mixed sizes",
			group:  vecGroup(MDRAID10, tib(4), tib(4), tib(8), tib(8), tib(8), tib(8)),
			source: "md(4): RAID10 near, six devices = three striped mirrored pairs",
			want:   Capacity{tib(40), tib(12), tib(12), tib(16)}, failures: 1,
		},
		// --- Btrfs (raid1 = 2 copies, raid1c3 = 3 copies; data must fit) ---
		{
			name:   "btrfs raid1 one device larger than the rest",
			group:  vecGroup(BtrfsRAID1, tib(2), tib(3), tib(10)),
			source: "Btrfs RAID profile docs: raid1 usable = min(total/2, total-largest)",
			want:   Capacity{tib(15), tib(5), tib(5), tib(5)}, failures: 1,
		},
		{
			name:   "btrfs raid1c3 three small devices bound copies",
			group:  vecGroup(BtrfsRAID1C3, tib(10), tib(2), tib(2), tib(2)),
			source: "Btrfs RAID profile docs: raid1c3, three copies on distinct devices",
			want:   Capacity{tib(16), tib(3), tib(6), tib(7)}, failures: 2,
		},
		{
			name:   "btrfs raid1c3 balanced",
			group:  vecGroup(BtrfsRAID1C3, tib(6), tib(6), tib(6), tib(6), tib(6)),
			source: "Btrfs RAID profile docs: raid1c3, total/3 when balanced",
			want:   Capacity{tib(30), tib(10), tib(20), 0}, failures: 2,
		},
		// --- SnapRAID (snapraid(8): parity drive >= largest data drive) ---
		{
			name:   "snapraid two parity levels",
			group:  vecSnap([]uint64{tib(4), tib(4), tib(8)}, []uint64{tib(8), tib(8)}),
			source: "snapraid(8): usable = sum of data disks, parity >= largest data disk",
			want:   Capacity{tib(32), tib(16), tib(16), 0}, failures: 2,
		},
		{
			name:   "snapraid three parity levels",
			group:  vecSnap([]uint64{tib(2), tib(5), tib(9)}, []uint64{tib(9), tib(9), tib(9)}),
			source: "snapraid(8): each parity drive at least the largest data disk",
			want:   Capacity{tib(43), tib(16), tib(27), 0}, failures: 3,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result, err := Calculate(Layout{tc.group})
			if err != nil {
				t.Fatalf("%s: unexpected error: %v", tc.source, err)
			}
			if result.Capacity != tc.want || result.Failures != tc.failures {
				t.Fatalf("%s: got capacity %+v failures %d; want %+v failures %d",
					tc.source, result.Capacity, result.Failures, tc.want, tc.failures)
			}
		})
	}
}

func TestCouncilVectorsConstraints(t *testing.T) {
	cases := []struct {
		name   string
		group  Group
		source string
		want   error
	}{
		{
			name:   "snapraid parity smaller than largest data",
			group:  vecSnap([]uint64{tib(3), tib(5)}, []uint64{tib(4)}),
			source: "snapraid(8): parity drive must be at least the largest data disk",
			want:   ErrInvalid,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Calculate(Layout{tc.group})
			if !errors.Is(err, tc.want) {
				t.Fatalf("%s: got %+v, %v; want error %v", tc.source, got, err, tc.want)
			}
		})
	}
}

// TestCouncilLVMVectors asserts the three LVM rows of deepseek-C-2.md (PE 4 MiB,
// --alloc normal): each leg is one _rmeta_ extent plus its _rimage_.
func TestCouncilLVMVectors(t *testing.T) {
	const pe = 4 << 20
	pvs := func(extents ...uint64) []LVMPV {
		out := make([]LVMPV, len(extents))
		for i, e := range extents {
			out[i] = LVMPV{ID: fmt.Sprintf("pv%d", i), FreeBytes: e * pe}
		}
		return out
	}
	for _, tt := range []struct {
		name   string
		layout LVMLayout
		want   LVMCapacity
	}{
		{"raid5 4x256", LVMLayout{LVMRAID5, 4, pe, "normal", pvs(256, 256, 256, 256)},
			LVMCapacity{VGFreePE: 1024, AllocatedPE: 1024, MetadataPE: 4, UsablePE: 765, UsableBytes: 3060 << 20}},
		{"raid6 5x256", LVMLayout{LVMRAID6, 5, pe, "normal", pvs(256, 256, 256, 256, 256)},
			LVMCapacity{VGFreePE: 1280, AllocatedPE: 1280, MetadataPE: 5, UsablePE: 765, UsableBytes: 3060 << 20}},
		{"raid5 mixed", LVMLayout{LVMRAID5, 4, pe, "normal", pvs(256, 128, 128, 256)},
			LVMCapacity{VGFreePE: 768, AllocatedPE: 512, MetadataPE: 4, UsablePE: 381, UsableBytes: 1524 << 20}},
	} {
		got, err := CalculateLVM(tt.layout)
		if err != nil || got != tt.want {
			t.Errorf("%s: got %+v, %v; want %+v", tt.name, got, err, tt.want)
		}
	}
}
