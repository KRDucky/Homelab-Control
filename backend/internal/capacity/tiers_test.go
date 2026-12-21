// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package capacity

import (
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"
)

func cache(k CacheKind, m CacheMode) *SSDCache {
	return &SSDCache{Kind: k, Mode: m, Devices: []SSD{{ID: "ssd", Bytes: 100, ReservedBytes: 10}}}
}

func TestSSDCache(t *testing.T) {
	for _, tc := range []struct {
		p    Profile
		kind CacheKind
		mode CacheMode
	}{
		{ZFSMirror, L2ARC, ReadOnly}, {RAIDZ1, L2ARC, ReadOnly}, {RAIDZ2, L2ARC, ReadOnly}, {RAIDZ3, L2ARC, ReadOnly},
		{LVMLinear, DMCache, WriteThrough}, {LVMLinear, DMCache, WriteBack}, {LVMLinear, DMWritecache, WriteBack},
		{MDRAID5, MDJournal, WriteThrough}, {MDRAID6, MDJournal, WriteBack},
		{MDRAID0, Bcache, WriteThrough}, {MDRAID1, Bcache, WriteBack}, {MDRAID10, Bcache, WriteThrough}, {MDRAID5, Bcache, WriteBack}, {MDRAID6, Bcache, WriteThrough},
	} {
		t.Run(fmt.Sprintf("%s/%s/%s", tc.p, tc.kind, tc.mode), func(t *testing.T) {
			s := Setup{Data: Layout{group(tc.p, 200, 300, 400, 500)}, Cache: cache(tc.kind, tc.mode)}
			r, err := CalculateSetup(s)
			if err != nil {
				t.Fatal(err)
			}
			if r.RawBytes != 1500 || r.CacheBytes != 90 || r.ReservedBytes != 10 || r.Cache.RawBytes != 100 || r.DataBytes != r.Data.UsableBytes || r.DataFailures != r.Data.Failures || r.Cache.Requirements == "" {
				t.Fatalf("%+v", r)
			}
			if r.Cache.DirtyDataAtRisk != (tc.mode == WriteBack) || (r.Cache.Warning != "") != (tc.mode == WriteBack) {
				t.Fatalf("incorrect write risk %+v", r.Cache)
			}
		})
	}
}

func tier(role TierRole, p Profile, id string, sizes ...uint64) Tier {
	g := group(p, sizes...)
	for i := range g.Drives {
		g.Drives[i].ID = fmt.Sprintf("%s-%d", id, i)
	}
	return Tier{Role: role, Group: g}
}

func zfsSetup() Setup {
	return Setup{
		Data:  Layout{group(RAIDZ2, 100, 100, 100, 100), tier(FastData, ZFSMirror, "other", 80, 80).Group},
		Cache: &SSDCache{Kind: L2ARC, Mode: ReadOnly, Devices: []SSD{{"read1", 40, 1}, {"read2", 60, 2}}},
		Tiers: []Tier{tier(SLOG, ZFSMirror, "log", 10, 12), tier(SpecialMetadata, ZFSMirror, "meta", 40, 42)},
	}
}

func TestZFSAllocationClasses(t *testing.T) {
	s := zfsSetup()
	s.Tiers[1].SmallBlockBytes = 16384
	r, err := CalculateSetup(s)
	if err != nil {
		t.Fatal(err)
	}
	want := Totals{RawBytes: 764, DataBytes: 280, RedundancyBytes: 330, UnavailableBytes: 4, CacheBytes: 97, ReservedBytes: 3, LogBytes: 10, SpecialBytes: 40}
	if r.Totals != want || r.DataFailures != 1 || r.Tiers[1].SmallBlockBytes != 16384 || !strings.Contains(r.Tiers[1].Placement, "small-block") {
		t.Fatalf("got %+v", r)
	}
	s.Tiers[0] = tier(SLOG, ZFSSingle, "log", 10)
	r, err = CalculateSetup(s)
	if err != nil || r.DataFailures != 1 || !strings.Contains(r.Tiers[0].Warning, "crash") {
		t.Fatalf("single log: %+v %v", r, err)
	}
	s.Tiers[1] = tier(SpecialMetadata, ZFSSingle, "meta", 40)
	r, err = CalculateSetup(s)
	if err != nil || r.DataFailures != 0 || r.Tiers[1].Warning == "" || r.DataBytes != 280 {
		t.Fatalf("single special: %+v %v", r, err)
	}
}

func TestFastData(t *testing.T) {
	for _, p := range []Profile{LVMLinear, MDRAID1, ZFSMirror} {
		s := Setup{Data: Layout{group(p, 20, 20)}, Tiers: []Tier{tier(FastData, p, "fast", 5, 5)}}
		r, err := CalculateSetup(s)
		if err != nil {
			t.Fatal(err)
		}
		if r.DataBytes != r.Data.UsableBytes+r.Tiers[0].UsableBytes || r.Tiers[0].Placement == "" || r.CacheBytes != 0 || r.RawBytes != 50 {
			t.Fatalf("%+v", r)
		}
	}
}

func TestSetupValidation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*Setup)
		want   error
	}{
		{"no-normal-vdev", func(s *Setup) { s.Data = nil }, ErrInvalid},
		{"cache-data-alias", func(s *Setup) { s.Cache.Devices[0].ID = "slot-0" }, ErrInvalid},
		{"cache-tier-alias", func(s *Setup) { s.Cache.Devices[0].ID = "log-0" }, ErrInvalid},
		{"tier-alias", func(s *Setup) { s.Tiers[1].Group.Drives[0].ID = "log-0" }, ErrInvalid},
		{"cache-too-small", func(s *Setup) { s.Cache.Devices[0].ReservedBytes = 40 }, ErrInvalid},
		{"cache-empty", func(s *Setup) { s.Cache.Devices = nil }, ErrInvalid},
		{"cache-no-mode", func(s *Setup) { s.Cache.Mode = "" }, ErrInvalid},
		{"l2arc-write", func(s *Setup) { s.Cache.Mode = WriteBack }, ErrUnsupported},
		{"md-mirror-journal", func(s *Setup) { *s = Setup{Data: Layout{group(MDRAID1, 10, 10)}, Cache: cache(MDJournal, WriteBack)} }, ErrUnsupported},
		{"writecache-through", func(s *Setup) {
			*s = Setup{Data: Layout{group(LVMLinear, 1)}, Cache: cache(DMWritecache, WriteThrough)}
		}, ErrUnsupported},
		{"multiple-write-devices", func(s *Setup) { s.Cache.Kind = DMCache }, ErrUnsupported},
		{"bcache-zfs", func(s *Setup) { s.Cache = cache(Bcache, WriteThrough) }, ErrUnsupported},
		{"cache-overflow", func(s *Setup) { s.Cache.Devices[1].Bytes = math.MaxUint64 }, ErrOverflow},
		{"tier-overflow", func(s *Setup) { s.Tiers[0] = tier(SLOG, ZFSSingle, "log", math.MaxUint64) }, ErrOverflow},
		{"too-many-groups", func(s *Setup) { s.Tiers = make([]Tier, MaxGroups) }, ErrLimit},
		{"too-many-devices", func(s *Setup) { s.Cache.Devices = make([]SSD, MaxDrives) }, ErrLimit},
		{"too-many-members", func(s *Setup) { s.Tiers[0].Group.Drives = make([]Drive, MaxDrives) }, ErrLimit},
		{"log-parity", func(s *Setup) { s.Tiers[0] = tier(SLOG, RAIDZ1, "log", 10, 10, 10) }, ErrUnsupported},
		{"missing-leg", func(s *Setup) { s.Tiers[0] = tier(SLOG, ZFSMirror, "log", 10) }, ErrInvalid},
		{"bad-single", func(s *Setup) { s.Tiers[0].Group.Profile = ZFSSingle }, ErrInvalid},
		{"small-block-power", func(s *Setup) { s.Tiers[1].SmallBlockBytes = 3072 }, ErrInvalid},
		{"small-block-wrong-role", func(s *Setup) { s.Tiers[0].SmallBlockBytes = 4096 }, ErrInvalid},
		{"foreign-tier", func(s *Setup) { s.Tiers[0] = tier(FastData, LVMLinear, "fast", 10) }, ErrUnsupported},
		{"unknown-role", func(s *Setup) { s.Tiers[0].Role = "other" }, ErrUnsupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := zfsSetup()
			tc.mutate(&s)
			r, err := CalculateSetup(s)
			if !errors.Is(err, tc.want) || !reflect.DeepEqual(r, SetupResult{}) {
				t.Fatalf("got %+v %v", r, err)
			}
		})
	}
}

func TestSetupReplacements(t *testing.T) {
	s := zfsSetup()
	plan, err := SimulateSetup(s, []Replacement{{"read1", 50}, {"read1", 60}, {"meta-0", 45}, {"log-0", 13}, {"other-0", 100}, {"other-1", 100}})
	if err != nil {
		t.Fatal(err)
	}
	a := plan.Stages
	if a[0].Totals.CacheBytes != 107 || a[1].PreviousBytes != 50 || a[1].Totals.CacheBytes != 117 || a[2].Totals.SpecialBytes != 42 || a[3].Totals.LogBytes != 12 || a[5].DataGainBytes != 20 {
		t.Fatal(a)
	}
	for i, v := range a {
		b := v.Totals
		if b.RawBytes != b.DataBytes+b.RedundancyBytes+b.UnavailableBytes+b.CacheBytes+b.ReservedBytes+b.LogBytes+b.SpecialBytes {
			t.Fatal(b)
		}
		if i < 5 && v.DataGainBytes != 0 {
			t.Fatal("non-data capacity counted as data", v)
		}
	}
	if !reflect.DeepEqual(s, zfsSetup()) {
		t.Fatal("input changed")
	}
	for _, tc := range []struct {
		steps []Replacement
		want  error
	}{
		{[]Replacement{{"read1", 50}, {"read1", 45}}, ErrUnsupported},
		{[]Replacement{{"missing", 2}}, ErrInvalid},
		{[]Replacement{{"read1", math.MaxUint64}}, ErrOverflow},
		{make([]Replacement, MaxStages+1), ErrLimit},
	} {
		if p, e := SimulateSetup(s, tc.steps); !errors.Is(e, tc.want) || !reflect.DeepEqual(p, SetupPlan{}) {
			t.Fatal(p, e)
		}
	}
	if _, err := SimulateSetup(Setup{}, nil); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if p, err := SimulateSetup(s, nil); err != nil || len(p.Stages) != 0 {
		t.Fatal(err)
	}
}

func BenchmarkTiered(b *testing.B) {
	s := zfsSetup()
	steps := []Replacement{{"read1", 80}, {"log-0", 20}, {"meta-0", 60}, {"other-0", 100}, {"other-1", 100}}
	b.Run("calculate", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := CalculateSetup(s); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("five-replacements", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := SimulateSetup(s, steps); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func TestSpecialPolicyIsPerDataset(t *testing.T) {
	s := zfsSetup()
	s.Tiers = append(s.Tiers, tier(SpecialMetadata, ZFSMirror, "second", 20, 20))
	s.Tiers[1].SmallBlockBytes = 4096
	if _, err := CalculateSetup(s); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	s.Tiers[2].SmallBlockBytes = 4096
	r, err := CalculateSetup(s)
	if err != nil || !r.Estimated || r.SpecialBytes != 60 {
		t.Fatal(r, err)
	}
}

func ExampleCalculateSetup() {
	const gb = 1_000_000_000
	s := Setup{
		Data:  Layout{{Profile: ZFSMirror, Drives: []Drive{{ID: "disk-a", Bytes: 8000 * gb}, {ID: "disk-b", Bytes: 8000 * gb}}}},
		Cache: &SSDCache{Kind: L2ARC, Mode: ReadOnly, Devices: []SSD{{ID: "read", Bytes: 500 * gb}}},
		Tiers: []Tier{
			{Role: SLOG, Group: Group{Profile: ZFSMirror, Drives: []Drive{{ID: "log-a", Bytes: 32 * gb}, {ID: "log-b", Bytes: 32 * gb}}}},
			{Role: SpecialMetadata, SmallBlockBytes: 16 << 10, Group: Group{Profile: ZFSMirror, Drives: []Drive{{ID: "meta-a", Bytes: 400 * gb}, {ID: "meta-b", Bytes: 400 * gb}}}},
		},
	}
	r, err := CalculateSetup(s)
	if err != nil {
		panic(err)
	}
	fmt.Println(r.DataBytes/gb, r.CacheBytes/gb, r.LogBytes/gb, r.SpecialBytes/gb)
	// Output: 8000 500 32 400
}
