// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package capacity

import (
	"errors"
	"math"
	"testing"
)

func TestLVMCapacity(t *testing.T) {
	const pe = 4 << 20
	// Per-PV tails cannot be combined. The excluded PV still counts in VG free.
	pvs := []LVMPV{
		{"a", 5*pe + pe - 1, false}, {"b", 10 * pe, false}, {"c", 7*pe + 1, false},
		{"d", 8 * pe, false}, {"e", 6 * pe, false}, {"f", 20 * pe, true},
	}
	for _, tt := range []struct {
		name                    string
		profile                 Profile
		images                  int
		policy                  string
		cost, metadata, logical uint64
	}{
		{"stripe", LVMStriped, 3, "normal", 21, 0, 21},
		{"no rmeta", LVMRAID0, 2, "normal", 16, 0, 16},
		{"mirror", LVMRAID1, 2, "normal", 16, 2, 7},
		{"three copies", LVMRAID1, 3, "normal", 21, 3, 6},
		{"dedicated parity", LVMRAID4, 3, "normal", 21, 3, 12},
		{"distributed parity", LVMRAID5, 4, "normal", 24, 4, 15},
		{"dual parity", LVMRAID6, 5, "normal", 25, 5, 12},
		{"two pairs", LVMRAID10, 4, "normal", 24, 4, 10},
		{"too few eligible", LVMRAID10, 6, "normal", 0, 0, 0},
		{"shared PVs", LVMRAID10, 6, "anywhere", 36, 6, 15},
		{"pooled remainder", LVMRAID5, 5, "anywhere", 35, 5, 24},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := CalculateLVM(LVMLayout{tt.profile, tt.images, pe, tt.policy, pvs})
			want := LVMCapacity{56, tt.cost, tt.metadata, tt.logical, tt.logical * pe}
			if err != nil || got != want {
				t.Fatalf("got %+v, %v; want %+v", got, err, want)
			}
		})
	}
}

func TestLVMBoundaries(t *testing.T) {
	pvs := []LVMPV{{"a", 4096, false}, {"b", 8192, false}}
	for _, tt := range []struct {
		layout LVMLayout
		want   error
	}{
		{LVMLayout{LVMRAID1, 2, 4096, "normal", pvs}, nil}, // metadata alone cannot form an LV
		{LVMLayout{LVMRAID1, -1, 4096, "normal", pvs}, ErrInvalid},
		{LVMLayout{LVMStriped, 1, 4096, "normal", pvs}, ErrInvalid},
		{LVMLayout{LVMRAID4, 2, 4096, "normal", pvs}, ErrInvalid},
		{LVMLayout{LVMRAID5, 2, 4096, "normal", pvs}, ErrInvalid},
		{LVMLayout{LVMRAID6, 4, 4096, "normal", pvs}, ErrInvalid},
		{LVMLayout{LVMRAID10, 2, 4096, "normal", pvs}, ErrInvalid},
		{LVMLayout{LVMRAID10, 5, 4096, "normal", pvs}, ErrInvalid},
		{LVMLayout{LVMRAID0, 2, 0, "normal", pvs}, ErrInvalid},
		{LVMLayout{LVMRAID0, 2, 4096, "inherit", pvs}, ErrUnsupported},
		{LVMLayout{MDRAID5, 3, 4096, "normal", pvs}, ErrUnsupported},
		{LVMLayout{LVMRAID1, MaxDrives + 1, 4096, "anywhere", pvs}, ErrLimit},
		{LVMLayout{LVMRAID1, 2, 4096, "normal", []LVMPV{pvs[0], pvs[0]}}, ErrInvalid},
		{LVMLayout{LVMRAID0, 2, 4096, "normal", []LVMPV{pvs[0], {"b", math.MaxUint64, false}}}, ErrOverflow},
	} {
		got, err := CalculateLVM(tt.layout)
		if !errors.Is(err, tt.want) || (err == nil && got != (LVMCapacity{VGFreePE: 3})) {
			t.Errorf("%+v: got %+v, %v; want error %v", tt.layout, got, err, tt.want)
		}
	}
}
