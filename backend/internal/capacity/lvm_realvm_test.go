// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package capacity

import "testing"

// Ground truth from real LVM, not from this package: on a disposable Debian 13
// VM (LVM 2.03.31, loop devices, 4 MiB extents, --alloc normal), the largest LV
// lvcreate accepts (binary search with --test, then created for real) and the
// extents it allocated. The guest script is testdata/lvm-vectors.sh (run as root
// in a disposable VM only: it creates loop devices and volume groups). Ubuntu
// 26.04 ships the same LVM 2.03.31 and gave identical results for all nine.
func TestCalculateLVMMatchesRealLVM(t *testing.T) {
	const pe = 4 << 20
	for _, v := range []struct {
		name            string
		profile         Profile
		images          int
		pvPE            []uint64
		usable, alloced uint64
	}{
		{"raid1-2x1G", LVMRAID1, 2, []uint64{255, 255}, 254, 510},
		{"raid5-3x1G", LVMRAID5, 3, []uint64{255, 255, 255}, 508, 765},
		{"raid5-mixed4", LVMRAID5, 3, []uint64{127, 255, 255, 511}, 508, 765},
		{"raid6-5x1G", LVMRAID6, 5, []uint64{255, 255, 255, 255, 255}, 762, 1275},
		{"raid6-mixed6", LVMRAID6, 5, []uint64{255, 255, 255, 511, 511, 127}, 762, 1275},
		{"raid10-4x1G", LVMRAID10, 4, []uint64{255, 255, 255, 255}, 508, 1020},
		{"raid0-3x1G", LVMRAID0, 3, []uint64{255, 255, 255}, 765, 765},
		{"striped-3mixed", LVMStriped, 3, []uint64{127, 255, 511}, 381, 381},
		{"raid6-7x2G", LVMRAID6, 7, []uint64{511, 511, 511, 511, 511, 511, 511}, 2550, 3577},
	} {
		pvs := make([]LVMPV, len(v.pvPE))
		for i, n := range v.pvPE {
			pvs[i] = LVMPV{ID: "pv" + string(rune('a'+i)), FreeBytes: n * pe}
		}
		got, err := CalculateLVM(LVMLayout{Profile: v.profile, Images: v.images, PEBytes: pe, Alloc: "normal", PVs: pvs})
		if err != nil {
			t.Fatalf("%s: %v", v.name, err)
		}
		if got.UsablePE != v.usable || got.AllocatedPE != v.alloced {
			t.Errorf("%s: usable %d allocated %d, lvcreate gave %d and %d", v.name, got.UsablePE, got.AllocatedPE, v.usable, v.alloced)
		}
	}
}
