// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package filesrename

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"homelab-control/backend/internal/filesinfo"
)

func TestIntermediateSlashRefused(t *testing.T) {
	steps := []Step{{Op: "suffix", Text: "/"}, {Op: "remove", Position: 4, Count: 1}}
	rows, err := Plan([]string{"note"}, nil, steps, Options{})
	want := []Result{{In: "note", Out: "note", Status: Refused, Reason: ErrBadName.Error()}}
	if err != nil || !slices.Equal(rows, want) {
		t.Fatalf("got %+v, %v, want %+v", rows, err, want)
	}
}

func TestSortKeepsInputCollisionPriority(t *testing.T) {
	steps := []Step{{Op: "template", Template: "cover.jpg"}}
	rows, err := Plan([]string{"z.jpg", "a.jpg"}, nil, steps, Options{Sort: true})
	want := []Result{
		{In: "z.jpg", Out: "cover.jpg", Status: Applied},
		{In: "a.jpg", Out: "a.jpg", Status: Refused, Reason: "name collision"},
	}
	if err != nil || !slices.Equal(rows, want) {
		t.Fatalf("got %+v, %v, want %+v", rows, err, want)
	}
}

func TestSortNumbersEqualNamesStably(t *testing.T) {
	names := []string{"log.txt", "log.txt"}
	rows, err := Plan(names, []string{"log.txt"}, []Step{{Op: "number"}}, Options{Sort: true})
	want := []Result{
		{In: "log.txt", Out: "log (1).txt", Status: Applied},
		{In: "log.txt", Out: "log (2).txt", Status: Applied},
	}
	if err != nil || !slices.Equal(rows, want) {
		t.Fatalf("got %+v, %v, want %+v", rows, err, want)
	}
}

func TestNumberStartSkipsReservations(t *testing.T) {
	names := []string{"z", "a", "b"}
	steps := []Step{{Op: "template", Template: "photo.jpg"}, {Op: "number", Start: 7, Width: 2}}
	occupied := []string{"photo (07).jpg", "photo (09).jpg"}
	for _, tc := range []struct {
		sorted bool
		want   []string
	}{
		{false, []string{"photo.jpg", "photo (08).jpg", "photo (10).jpg"}},
		{true, []string{"photo (10).jpg", "photo.jpg", "photo (08).jpg"}},
	} {
		rows, err := Plan(names, occupied, steps, Options{Sort: tc.sorted})
		if err != nil || len(rows) != len(names) {
			t.Fatal(rows, err)
		}
		for i, out := range tc.want {
			if rows[i] != (Result{In: names[i], Out: out, Status: Applied}) {
				t.Fatalf("sort=%t row %d: %+v, want %q", tc.sorted, i, rows[i], out)
			}
		}
	}
}

func TestLiteralExpansionGuard(t *testing.T) {
	// Plan also rejects oversize outputs. Check apply before that second check.
	step := Step{Op: "find-replace", Find: "x", Replace: "é"}
	if out, err := step.apply(strings.Repeat("x", 128), 1, 1); err != ErrBadName || out != "" {
		t.Fatalf("256 bytes: got %d bytes, %v", len(out), err)
	}
	if out, err := step.apply(strings.Repeat("x", 127)+"!", 1, 1); err != nil || out != strings.Repeat("é", 127)+"!" {
		t.Fatal(out, err)
	}
}

func TestMovingSources(t *testing.T) {
	steps := []Step{{Op: "prefix", Text: "x"}, {Op: "number"}}
	for _, tc := range []struct {
		occupied []string
		first    string
	}{
		{nil, "xa"}, {[]string{"xa"}, "xa (1)"},
	} {
		rows, err := Plan([]string{"a", "xa"}, tc.occupied, steps, Options{})
		want := []Result{{In: "a", Out: tc.first, Status: Applied}, {In: "xa", Out: "xxa", Status: Applied}}
		if err != nil || !slices.Equal(rows, want) {
			t.Fatal(tc, rows, err)
		}
	}
}

func TestNumberRollbackDoesNotRetry(t *testing.T) {
	// Reclaim two short targets that would each have room for a counter.
	full := strings.Repeat("q", 255)
	steps := []Step{{Op: "find-replace", Find: "end", Replace: full}, {Op: "find-replace", Find: "mid", Replace: "end"}, {Op: "find-replace", Find: "first", Replace: "mid"}, {Op: "number"}}
	rows, err := Plan([]string{"first", "mid", "end"}, []string{full}, steps, Options{})
	want := []Result{
		{In: "first", Out: "first", Status: Refused, Reason: "source retained"},
		{In: "mid", Out: "mid", Status: Refused, Reason: "source retained"},
		{In: "end", Out: "end", Status: Refused, Reason: "numbered name unavailable"},
	}
	if err != nil || !slices.Equal(rows, want) {
		t.Fatal(rows, err)
	}
}

func TestUnsafeOutputVersusInvalidRule(t *testing.T) {
	names := []string{"hit", "miss"}
	for _, bad := range []string{"/", "\\", "\x00"} {
		for _, step := range []Step{
			{Op: "prefix", Text: bad}, {Op: "extension", Action: "set", Extension: bad},
			{Op: "template", Template: "{name}" + bad}, {Op: "find-replace", Find: "hit", Replace: bad}, {Op: "number", Separator: bad},
		} {
			rows, err := Plan(names, []string{"hit"}, []Step{step}, Options{Version: 1})
			reason := ErrBadName.Error()
			if step.Op == "number" {
				reason = "numbered name unavailable"
			}
			want := []Result{{In: "hit", Out: "hit", Status: Refused, Reason: reason}, {In: "miss", Out: "miss", Status: Unapplied}}
			if step.Op != "number" && step.Op != "find-replace" {
				want[1].Status, want[1].Reason = Refused, reason
			}
			if err != nil || !slices.Equal(rows, want) {
				t.Fatalf("%s %q: %+v %v", step.Op, bad, rows, err)
			}
		}
	}
	for _, step := range []Step{{Op: "prefix", Text: "\xff"}, {Op: "template", Template: "{"}, {Op: "number", Start: -1}} {
		if rows, err := Plan(names, nil, []Step{step}, Options{Version: 1}); err != ErrBadStep || rows != nil {
			t.Fatal(step, rows, err)
		}
	}
}

func FuzzPlan(f *testing.F) {
	f.Add("a|xa|xxa", "xxxa", uint8(0))
	f.Add("z|a|a|b", "a", uint8(13))
	f.Add("é|..|/|\xff|b", "x", uint8(2))
	f.Add("alpha|alphalpha|alpHa", "alpha", uint8(7))
	f.Fuzz(func(t *testing.T, batch, blocked string, flags uint8) {
		if len(batch) > 512 || len(blocked) > 255 {
			return
		}
		names := strings.SplitN(batch, "|", 8)
		occupied := []string{blocked}
		rules := [...]Step{
			{Op: "prefix", Text: "x"},
			{Op: "template", Template: "a"},
			{Op: "find-replace", Find: "x"},
			{Op: "find-replace", Mode: "fuzzy", Find: "alpha", Replace: "x", MaxDist: 1},
		}
		steps := []Step{rules[flags&3]}
		numbered := flags&4 != 0
		if numbered {
			steps = append(steps, Step{Op: "number", Start: int(flags >> 4)})
		}
		opts := Options{Sort: flags&8 != 0}
		source, reserved, original := slices.Clone(names), slices.Clone(occupied), slices.Clone(steps)
		run := func() []Result {
			rows, err := Plan(names, occupied, steps, opts)
			if err != nil || len(rows) != len(names) || !slices.Equal(names, source) || !slices.Equal(occupied, reserved) || !slices.Equal(steps, original) {
				t.Fatal("invalid batch result or mutated input", rows, err)
			}
			return rows
		}
		rows := slices.Clone(run())
		if !slices.Equal(rows, run()) {
			t.Fatal("inconsistent preview")
		}
		retained, seen := map[string]bool{}, map[string]bool{}
		for i, r := range rows {
			if r.In != names[i] {
				t.Fatal("reordered row", r)
			}
			if r.Status == Refused {
				if r.In != r.Out || r.Reason == "" {
					t.Fatal("bad refusal", r)
				}
				retained[r.In] = true
				continue
			}
			want := Applied
			if r.In == r.Out {
				want = Unapplied
				retained[r.In] = true
			}
			if r.Status != want || r.Reason != "" || filesinfo.ValidName(r.In) != nil || filesinfo.ValidName(r.Out) != nil || seen[r.Out] {
				t.Fatal("bad accepted row", r, rows)
			}
			seen[r.Out] = true
		}
		for _, r := range rows {
			if r.Status == Refused {
				continue
			}
			if r.Out == blocked && (numbered || r.Status == Applied) || r.Status == Applied && retained[r.Out] {
				t.Fatal("reserved target", r, rows)
			}
		}
	})
}

func BenchmarkPlanScale(b *testing.B) {
	for _, size := range []int{100, 1000, 10000, 100000} {
		names := make([]string, size)
		for i := range names {
			names[i] = fmt.Sprintf("photo-%06d.jpg", size-i)
		}
		for _, tc := range []struct {
			name string
			step Step
		}{
			{"collision", Step{Op: "template", Template: "photo.jpg"}},
			{"fuzzy", Step{Op: "find-replace", Mode: "fuzzy", Find: "phxto", Replace: "image", MaxDist: 1}},
		} {
			b.Run(fmt.Sprintf("%s/%d", tc.name, size), func(b *testing.B) {
				steps := []Step{tc.step, {Op: "number"}}
				b.ReportAllocs()
				for b.Loop() {
					rows, err := Plan(names, nil, steps, Options{Sort: true})
					if err != nil || len(rows) != size || rows[0].Status != Applied {
						b.Fatal(size, err)
					}
				}
			})
		}
	}
}

// Run with HC_RENAME_STRESS=1 go test -run '^$' -bench '^BenchmarkRepeatedFuzzy$' -benchtime=1x -benchmem
func BenchmarkRepeatedFuzzy(b *testing.B) {
	if os.Getenv("HC_RENAME_STRESS") != "1" {
		b.Skip("set HC_RENAME_STRESS=1 for the repeated fuzzy benchmark")
	}
	// Tied regions keep every name at 255 bytes for all 32 scans.
	names := make([]string, 1000)
	prefix := strings.Repeat("a", 252)
	for i := range names {
		names[i] = fmt.Sprintf("%s%03d", prefix, i)
	}
	needle := strings.Repeat("a", 128)
	steps := make([]Step, 32)
	for i := range steps {
		steps[i] = Step{Op: "find-replace", Mode: "fuzzy", Find: needle, Replace: "x", MaxDist: 2}
	}
	b.ReportAllocs()
	for b.Loop() {
		rows, err := Plan(names, nil, steps, Options{})
		if err != nil || len(rows) != len(names) {
			b.Fatal(len(rows), err)
		}
		for i, r := range rows {
			if r.Status != Unapplied || r.Out != names[i] {
				b.Fatalf("unexpected fuzzy result at row %d: %+v", i, r)
			}
		}
	}
}
