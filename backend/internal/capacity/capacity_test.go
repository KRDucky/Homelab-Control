// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package capacity

import (
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func group(p Profile, sizes ...uint64) Group {
	g := Group{Profile: p}
	for i, size := range sizes {
		g.Drives = append(g.Drives, Drive{ID: fmt.Sprintf("slot-%d", i), Bytes: size})
	}
	return g
}

func snap(data, parity []uint64) Group {
	g := group(SnapRAID, append(slices.Clone(data), parity...)...)
	for i := len(data); i < len(g.Drives); i++ {
		g.Drives[i].Parity = true
	}
	return g
}

func TestCapacity(t *testing.T) {
	for _, tc := range []struct {
		name     string
		group    Group
		want     Capacity
		failures int
	}{
		{"mirror", group(ZFSMirror, 8, 8), Capacity{16, 8, 8, 0}, 1},
		{"three-way", group(ZFSMirror, 8, 10, 14), Capacity{32, 8, 16, 8}, 2},
		{"raidz1", group(RAIDZ1, 4, 6, 8), Capacity{18, 8, 4, 6}, 1},
		{"raidz2", group(RAIDZ2, 4, 4, 4, 4, 4), Capacity{20, 12, 8, 0}, 2},
		{"raidz3", group(RAIDZ3, 4, 4, 6, 8, 10), Capacity{32, 8, 12, 12}, 3},
		{"zoned", group(MDRAID0, 4, 9), Capacity{13, 13, 0, 0}, 0},
		{"md-mirror", group(MDRAID1, 5, 9), Capacity{14, 5, 5, 4}, 1},
		{"md5", group(MDRAID5, 5, 6, 7), Capacity{18, 10, 5, 3}, 1},
		{"md6", group(MDRAID6, 5, 6, 7, 8), Capacity{26, 10, 10, 6}, 2},
		{"near-two", group(MDRAID10, 4, 4, 4, 4), Capacity{16, 8, 8, 0}, 1},
		{"odd-width", group(MDRAID10, 5, 7, 9), Capacity{21, 7, 7, 7}, 1},
		{"single", group(BtrfsSingle, 8, 3), Capacity{11, 11, 0, 0}, 0},
		{"stripe", group(BtrfsRAID0, 4, 4, 4), Capacity{12, 12, 0, 0}, 0},
		{"stripe-limited", group(BtrfsRAID0, 2, 3, 9), Capacity{14, 10, 0, 4}, 0},
		{"distinct-copies", group(BtrfsRAID1, 4, 4, 8), Capacity{16, 8, 8, 0}, 1},
		{"one-large", group(BtrfsRAID1, 1, 10, 2), Capacity{13, 3, 3, 7}, 1},
		{"three-copies", group(BtrfsRAID1C3, 10, 10, 2, 2), Capacity{24, 4, 8, 12}, 2},
		{"four-copies", group(BtrfsRAID1C4, 7, 7, 7, 7, 7), Capacity{35, 8, 24, 3}, 3},
		{"three-large", group(BtrfsRAID1C4, 9, 1, 9, 2, 9), Capacity{30, 3, 9, 18}, 3},
		{"linear", group(LVMLinear, 1, 2, 9), Capacity{12, 12, 0, 0}, 0},
		{"branches", group(MergerFS, 2, 12, 4), Capacity{18, 18, 0, 0}, 0},
		{"one-parity", snap([]uint64{2, 8}, []uint64{8}), Capacity{18, 10, 8, 0}, 1},
		{"two-parity", snap([]uint64{5, 8}, []uint64{10, 9}), Capacity{32, 13, 16, 3}, 2},
		{"maximum", group(LVMLinear, math.MaxUint64), Capacity{math.MaxUint64, math.MaxUint64, 0, 0}, 0},
		{"maximum-stripe", group(BtrfsRAID0, math.MaxUint64-1, 1), Capacity{math.MaxUint64, 2, 0, math.MaxUint64 - 2}, 0},
		{"maximum-copies", group(BtrfsRAID1, 1, math.MaxUint64-1), Capacity{math.MaxUint64, 1, 1, math.MaxUint64 - 2}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := Calculate(Layout{tc.group})
			if err != nil {
				t.Fatal(err)
			}
			if !result.Estimated || result.Capacity != tc.want || result.Failures != tc.failures || len(result.Groups) != 1 {
				t.Fatalf("got %+v, want %+v failures %d", result, tc.want, tc.failures)
			}
			g := result.Groups[0]
			if g.Capacity != tc.want || g.Protection == "" || g.Replacement == "" || g.Expansion == "" {
				t.Fatalf("incomplete result %+v", g)
			}
			if (g.UnavailableBytes != 0 || g.Failures == 0) && g.Warning == "" {
				t.Fatal("missing warning")
			}
		})
	}
}

func TestBlocking(t *testing.T) {
	badID := func(id string) Group { return Group{Profile: LVMLinear, Drives: []Drive{{ID: id, Bytes: 1}}} }
	for _, tc := range []struct {
		name   string
		layout Layout
		want   error
	}{
		{"none", nil, ErrInvalid},
		{"empty", Layout{group(MergerFS)}, ErrInvalid},
		{"unknown", Layout{group("mdadm/raid50", 1, 1)}, ErrUnsupported},
		{"mixed-backends", Layout{group(ZFSMirror, 2, 3), group(LVMLinear, 1)}, ErrUnsupported},
		{"empty-id", Layout{badID("")}, ErrInvalid},
		{"device-path", Layout{badID("/dev/sda")}, ErrInvalid},
		{"long-id", Layout{badID(strings.Repeat("x", MaxIDBytes+1))}, ErrInvalid},
		{"duplicates", Layout{group(ZFSMirror, 1, 1), group(RAIDZ1, 1, 1, 1)}, ErrInvalid},
		{"zero", Layout{group(MDRAID5, 1, 0, 1)}, ErrInvalid},
		{"min-mirror", Layout{group(ZFSMirror, 1)}, ErrInvalid},
		{"min-z1", Layout{group(RAIDZ1, 1)}, ErrInvalid},
		{"min-z2", Layout{group(RAIDZ2, 1, 1)}, ErrInvalid},
		{"min-z3", Layout{group(RAIDZ3, 1, 1, 1)}, ErrInvalid},
		{"min-md5", Layout{group(MDRAID5, 1, 1)}, ErrInvalid},
		{"min-md6", Layout{group(MDRAID6, 1, 1, 1)}, ErrInvalid},
		{"min-copies", Layout{group(BtrfsRAID1C4, 1, 2, 3)}, ErrInvalid},
		{"wrong-parity-role", Layout{{Profile: MergerFS, Drives: []Drive{{"a", 1, true}}}}, ErrInvalid},
		{"missing-parity", Layout{snap([]uint64{1, 2}, nil)}, ErrInvalid},
		{"missing-data", Layout{snap(nil, []uint64{1, 2})}, ErrInvalid},
		{"small-second-parity", Layout{snap([]uint64{3, 5}, []uint64{9, 4})}, ErrInvalid},
		{"too-many-parity", Layout{snap([]uint64{1}, []uint64{1, 1, 1, 1, 1, 1, 1})}, ErrUnsupported},
		{"raw-overflow", Layout{group(MDRAID1, math.MaxUint64, 1)}, ErrOverflow},
		{"vdev-overflow", Layout{group(ZFSMirror, math.MaxUint64-2, 1), {Profile: ZFSMirror, Drives: []Drive{{"a", 1, false}, {"b", 1, false}}}}, ErrOverflow},
		{"group-limit", make(Layout, MaxGroups+1), ErrLimit},
		{"drive-limit", Layout{{Profile: LVMLinear, Drives: make([]Drive, MaxDrives+1)}}, ErrLimit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Calculate(tc.layout)
			if !errors.Is(err, tc.want) || !reflect.DeepEqual(got, Result{}) {
				t.Fatalf("got %+v, %v", got, err)
			}
		})
	}
}

func TestStagedPool(t *testing.T) {
	layout := Layout{
		group(ZFSMirror, 4, 4),
		{Profile: RAIDZ2, Drives: []Drive{{"a", 2, false}, {"b", 2, false}, {"c", 2, false}, {"d", 2, false}}},
	}
	steps := []Replacement{{"slot-0", 8}, {"a", 4}, {"slot-1", 8}, {"b", 4}, {"c", 4}, {"d", 4}, {"slot-0", 9}}
	plan, err := Simulate(layout, steps)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Initial.Failures != 1 || plan.Initial.Capacity != (Capacity{16, 8, 8, 0}) || len(plan.Stages) != len(steps) {
		t.Fatalf("%+v", plan)
	}
	for i, want := range []uint64{8, 8, 12, 12, 12, 16, 16} {
		s := plan.Stages[i]
		if s.Capacity.UsableBytes != want || s.GainBytes != []uint64{0, 0, 4, 0, 0, 4, 0}[i] || (s.Warning != "") != (s.GainBytes == 0) {
			t.Fatalf("stage %d: %+v", i, s)
		}
		if s.Capacity.RawBytes != s.Capacity.UsableBytes+s.Capacity.RedundancyBytes+s.Capacity.UnavailableBytes {
			t.Fatal("lost bytes")
		}
	}
	if layout[0].Drives[0].Bytes != 4 || layout[1].Drives[0].Bytes != 2 || plan.Stages[6].PreviousBytes != 8 {
		t.Fatal("slot history or input changed")
	}
}

func TestStageValidation(t *testing.T) {
	layout := Layout{snap([]uint64{4}, []uint64{4})}
	data, parity := Replacement{"slot-0", 8}, Replacement{"slot-1", 8}
	for _, tc := range []struct {
		steps []Replacement
		want  error
	}{
		{[]Replacement{data, parity}, ErrInvalid},
		{[]Replacement{parity, {"missing", 3}}, ErrInvalid},
		{[]Replacement{{"slot-0", 0}}, ErrInvalid},
		{[]Replacement{{"slot-0", 2}}, ErrUnsupported},
		{[]Replacement{{"slot-1", math.MaxUint64}}, ErrOverflow},
		{make([]Replacement, MaxStages+1), ErrLimit},
	} {
		p, err := Simulate(layout, tc.steps)
		if !errors.Is(err, tc.want) || !reflect.DeepEqual(p, Plan{}) {
			t.Fatalf("got %+v, %v", p, err)
		}
	}
	p, err := Simulate(layout, []Replacement{parity, data})
	if err != nil || p.Stages[0].GainBytes != 0 || p.Stages[1].GainBytes != 4 || p.Stages[1].Capacity.RedundancyBytes != 8 {
		t.Fatalf("%+v %v", p, err)
	}
}

// Compare the placement bound with exhaustive single-byte placement on
// small devices. Every replica of a logical byte needs a distinct slot.
func TestPlacementBound(t *testing.T) {
	for copies, profile := range map[int]Profile{2: BtrfsRAID1, 3: BtrfsRAID1C3, 4: BtrfsRAID1C4} {
		memo := map[[4]uint64]uint64{}
		var best func([4]uint64) uint64
		best = func(a [4]uint64) uint64 {
			if v, ok := memo[a]; ok {
				return v
			}
			var v uint64
			for mask := 1; mask < 16; mask++ {
				b, n := a, 0
				for i := range b {
					if mask&(1<<i) != 0 && b[i] > 0 {
						b[i]--
						n++
					}
				}
				if n == copies {
					v = max(v, 1+best(b))
				}
			}
			memo[a] = v
			return v
		}
		for i := range 256 {
			a := [4]uint64{}
			for j := range a {
				a[j] = 1 + uint64((i>>(2*j))&3)
			}
			got, err := Calculate(Layout{group(profile, a[:]...)})
			if err != nil || got.UsableBytes != best(a) {
				t.Fatalf("%s %v: %+v %v", profile, a, got, err)
			}
		}
	}
}

func ExampleSimulate() {
	layout := Layout{{Profile: ZFSMirror, Drives: []Drive{{ID: "left", Bytes: 4_000_000_000_000}, {ID: "right", Bytes: 4_000_000_000_000}}}}
	plan, err := Simulate(layout, []Replacement{{ID: "left", Bytes: 8_000_000_000_000}, {ID: "right", Bytes: 8_000_000_000_000}})
	if err != nil {
		panic(err)
	}
	for _, stage := range plan.Stages {
		fmt.Println(stage.Replacement.ID, stage.GainBytes)
	}
	// Output:
	// left 0
	// right 4000000000000
}

func BenchmarkCalculate(b *testing.B) {
	for _, n := range []int{8, MaxDrives} {
		layout, _ := benchmarkInputs(n)
		b.Run(fmt.Sprintf("%d-drives", n), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := Calculate(layout); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
func BenchmarkSimulate(b *testing.B) {
	for _, n := range []int{8, MaxStages} {
		layout, upgrades := benchmarkInputs(n)
		b.Run(fmt.Sprintf("%d-stages", n), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := Simulate(layout, upgrades); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
func benchmarkInputs(n int) (Layout, []Replacement) {
	g := Group{Profile: BtrfsRAID1C3}
	steps := make([]Replacement, n)
	for i := range n {
		id := fmt.Sprintf("slot-%d", i)
		g.Drives = append(g.Drives, Drive{ID: id, Bytes: 4_000_000_000_000})
		steps[i] = Replacement{ID: id, Bytes: 8_000_000_000_000}
	}
	return Layout{g}, steps
}

func TestReplacementMatchesFreshLayout(t *testing.T) {
	for _, p := range []Profile{ZFSMirror, RAIDZ1, RAIDZ2, RAIDZ3, MDRAID0, MDRAID1, MDRAID5, MDRAID6, MDRAID10, BtrfsSingle, BtrfsRAID0, BtrfsRAID1, BtrfsRAID1C3, BtrfsRAID1C4, LVMLinear, MergerFS, SnapRAID} {
		t.Run(string(p), func(t *testing.T) {
			g := group(p, 2, 3, 4, 10)
			if p == SnapRAID {
				g.Drives[3].Parity = true
			}
			plan, err := Simulate(Layout{g}, []Replacement{{"slot-0", 6}})
			if err != nil {
				t.Fatal(err)
			}
			if len(plan.Stages) != 1 || g.Drives[0].Bytes != 2 {
				t.Fatal("expected one non-mutating stage")
			}
			g.Drives[0].Bytes = 6
			fresh, err := Calculate(Layout{g})
			if err != nil || plan.Stages[0].Capacity != fresh.Capacity || plan.Stages[0].Group != fresh.Groups[0] {
				t.Fatalf("stage differs from calculation: %+v, %v", plan, err)
			}
		})
	}
}

func TestSimulationLimits(t *testing.T) {
	layout, steps := benchmarkInputs(MaxDrives)
	if p, err := Simulate(layout, steps); err != nil || len(p.Stages) != MaxStages {
		t.Fatal(err)
	}
	if _, err := Simulate(nil, nil); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if p, err := Simulate(layout, nil); err != nil || len(p.Stages) != 0 {
		t.Fatal(err)
	}
}
