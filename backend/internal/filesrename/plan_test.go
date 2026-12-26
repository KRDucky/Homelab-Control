// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package filesrename

import (
	"slices"
	"strings"
	"testing"

	"homelab-control/backend/internal/filesinfo"
)

func check(t *testing.T, in, out string, status Status, steps ...Step) {
	t.Helper()
	got, err := Plan([]string{in}, nil, steps, Options{})
	if err != nil || len(got) != 1 || got[0].In != in || got[0].Out != out || got[0].Status != status || status == Refused && got[0].Reason == "" {
		t.Fatalf("%q %+v: %+v %v, want %q %s", in, steps, got, err, out, status)
	}
}

func TestSteps(t *testing.T) {
	literal := Step{Op: "find-replace", Find: "o", Replace: "0"}
	check(t, "photo (1).jpg", "photo.jpg", Applied, Step{Op: "find-replace", Find: " (1)"})
	check(t, "photo", "ph0t0", Applied, literal)
	literal.FirstOnly = true
	check(t, "photo", "ph0to", Applied, literal)
	miss := Step{Op: "find-replace", Find: "z", Replace: "x"}
	check(t, "photo", "photo", Unapplied, miss)
	for pos, want := range map[int]string{0: "_v2café.txt", 4: "café_v2.txt", 8: "café.txt_v2", 9: "café.txt", -1: "café.txt"} {
		status := Applied
		if pos < 0 || pos > 8 {
			status = Refused
		}
		check(t, "café.txt", want, status, Step{Op: "insert", Position: pos, Text: "_v2"})
	}
	check(t, "e\u0301", "e_\u0301", Applied, Step{Op: "insert", Position: 1, Text: "_"})
	check(t, "café.txt", "caf.txt", Applied, Step{Op: "remove", Position: 3, Count: 1})
	check(t, "café.txt", "café.txt", Refused, Step{Op: "remove", Position: 8, Count: 1})
	check(t, "report.txt", "copy-report.txt", Applied, Step{Op: "prefix", Text: "copy-"})
	check(t, "report.txt", "report.txt-bak", Applied, Step{Op: "suffix", Text: "-bak"})
	md := Step{Op: "extension", Action: "set", Extension: "md"}
	strip := Step{Op: "extension", Action: "remove"}
	for _, name := range []string{"archive", ".bashrc"} {
		check(t, name, name+".md", Applied, md)
		check(t, name, name, Unapplied, strip)
	}
	check(t, "archive.tar.gz", "archive.tar.txt", Applied, Step{Op: "extension", Action: "set", Extension: "txt"})
	check(t, "archive.tar.gz", "archive.tar", Applied, strip)
	check(t, "archive.", "archive", Applied, strip)
	check(t, "my report.txt", "2026-my_report.md", Applied, Step{Op: "find-replace", Find: " ", Replace: "_"}, Step{Op: "prefix", Text: "2026-"}, md)
	suffix := Step{Op: "suffix", Text: "_ok"}
	check(t, "a.txt", "a.txt_ok", Applied, miss, suffix)
	check(t, "ab.txt", "ab.txt", Refused, Step{Op: "insert", Position: 99, Text: "x"}, suffix)
	check(t, "a", "a", Refused, suffix, Step{Op: "prefix", Text: "/"})
	check(t, "a.txt", "A.TXT", Applied, Step{Op: "template", Template: "{name:upper}"})
	check(t, "a.txt", "{A}.txt", Applied, Step{Op: "template", Template: "{{{stem:upper}}}{ext}"})
}

func TestFuzzy(t *testing.T) {
	s := Step{Op: "find-replace", Mode: "fuzzy", Find: "report", Replace: "draft", MaxDist: 1, Threshold: 0.8}
	for _, name := range []string{"report-1.txt", "repost-1.txt"} {
		check(t, name, "draft-1.txt", Applied, s)
	}
	for _, name := range []string{"reprot-1.txt", "rep-1.txt", "report report.txt", "repost repost"} {
		check(t, name, name, Unapplied, s)
	}
	s.Find = "aéc"
	s.Threshold = 0
	check(t, "abc", "abc", Unapplied, s)
	s.ThresholdSet = true
	check(t, "abc", "draft", Applied, s)
	s.Find = "abcdef"
	s.MaxDist = 2
	check(t, "abxxef", "draft", Applied, s)
}

func TestValidation(t *testing.T) {
	full := strings.Repeat("界", 85)
	for _, s := range []string{"", ".", "..", "a/b", "a\\b", "\x00", "\xff", "a", ".bashrc", "café.txt", full, full + "x"} {
		bad := filesinfo.ValidName(s) != nil
		if (validName(s) != nil) != bad {
			t.Fatal(s)
		}
		if bad {
			check(t, s, s, Refused)
		}
	}
	check(t, full, full, Refused, Step{Op: "prefix", Text: "x"})
	for _, step := range []Step{{}, {Op: "remove"}, {Op: "prefix"}, {Op: "suffix"}, {Op: "find-replace"}, {Op: "find-replace", Find: "x", Mode: "fuzzy", MaxDist: 3}, {Op: "extension", Action: "set", Extension: ".txt"}, {Op: "template", Template: "{q}"}, {Op: "template", Template: "{name:bad}"}, {Op: "template", Template: "{"}} {
		if _, err := Plan(nil, nil, []Step{step}, Options{}); err != ErrBadStep {
			t.Fatal(step, err)
		}
	}
	if _, err := Plan(nil, nil, []Step{{Op: "number"}, {Op: "number"}}, Options{}); err != ErrBadStep {
		t.Fatal(err)
	}
}

func TestBatch(t *testing.T) {
	number := Step{Op: "number"}
	for _, tc := range []struct {
		names, occupied []string
		steps           []Step
		sort            bool
		want            []string
		statuses        []Status
	}{
		{[]string{"a.txt", "a.txt"}, nil, []Step{number}, false, []string{"a.txt", "a (1).txt"}, []Status{Unapplied, Applied}},
		{[]string{"a.txt", "a.txt", "a.txt"}, nil, []Step{number}, false, []string{"a.txt", "a (1).txt", "a (2).txt"}, []Status{Unapplied, Applied, Applied}},
		{[]string{"a.txt"}, []string{"a.txt", "a (1).txt"}, []Step{number}, false, []string{"a (2).txt"}, []Status{Applied}},
		{[]string{"a.txt"}, []string{"a.txt"}, []Step{{Op: "number", Width: 3}}, false, []string{"a (001).txt"}, []Status{Applied}},
		{[]string{"a.txt"}, []string{"a.txt"}, []Step{{Op: "number", Separator: "_"}}, false, []string{"a_(1).txt"}, []Status{Applied}},
		{[]string{"a.jpg", "b.jpg"}, nil, []Step{{Op: "template", Template: "IMG_{i:03}_{stem}{ext}"}}, false, []string{"IMG_001_a.jpg", "IMG_002_b.jpg"}, []Status{Applied, Applied}},
		{[]string{"b", "a"}, nil, []Step{{Op: "template", Template: "{i}-{n}"}}, true, []string{"1-2", "2-1"}, []Status{Applied, Applied}},
		{[]string{"b", "a"}, nil, []Step{{Op: "template", Template: "x"}, number}, true, []string{"x (1)", "x"}, []Status{Applied, Applied}},
		{[]string{"b", "a"}, nil, []Step{{Op: "template", Template: "x"}}, false, []string{"x", "a"}, []Status{Applied, Refused}},
		{[]string{"a", "xa"}, []string{"xxa"}, []Step{{Op: "prefix", Text: "x"}}, false, []string{"a", "xa"}, []Status{Refused, Refused}},
	} {
		names, occupied, steps := slices.Clone(tc.names), slices.Clone(tc.occupied), slices.Clone(tc.steps)
		got, err := Plan(names, occupied, steps, Options{Sort: tc.sort})
		if err != nil || len(got) != len(names) || !slices.Equal(names, tc.names) || !slices.Equal(steps, tc.steps) || !slices.Equal(occupied, tc.occupied) {
			t.Fatal(tc, err)
		}
		seen := map[string]bool{}
		for i, r := range got {
			if r.In != names[i] || r.Out != tc.want[i] || r.Status != tc.statuses[i] || seen[r.Out] {
				t.Fatal(tc, got)
			}
			seen[r.Out] = true
		}
	}
}

func TestPresets(t *testing.T) {
	for key, want := range map[string][]Step{
		"lowercase":             {{Op: "template", Template: "{name:lower}"}},
		"uppercase":             {{Op: "template", Template: "{name:upper}"}},
		"spaces-to-underscores": {{Op: "find-replace", Find: " ", Replace: "_"}},
		"strip-extension":       {{Op: "extension", Action: "remove"}},
		"numbered-copies":       {{Op: "number"}},
		"web-safe":              {{Op: "find-replace", Find: " ", Replace: "-"}, {Op: "template", Template: "{name:lower}"}},
	} {
		if got, err := Preset(key); err != nil || !slices.Equal(got, want) {
			t.Fatal(key, got, err)
		}
	}
}

func BenchmarkPlan(b *testing.B) {
	names := []string{"report-1.txt", "repost-1.txt", "reprot-1.txt", "rep-1.txt", "report report.txt"}
	steps := []Step{{Op: "find-replace", Mode: "fuzzy", Find: "report", Replace: "draft", MaxDist: 1}, {Op: "number"}}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := Plan(names, nil, steps, Options{}); err != nil {
			b.Fatal(err)
		}
	}
}

func TestRetainedSources(t *testing.T) {
	got, err := Plan([]string{"A", "a"}, nil, []Step{{Op: "template", Template: "{name:lower}"}}, Options{})
	if err != nil || got[0].Status != Refused || got[0].Out != "A" || got[1].Status != Unapplied {
		t.Fatal(got, err)
	}
}

func TestFuzzyRegions(t *testing.T) {
	// Independent exhaustive oracle for short repeated strings, including
	// different edit paths to one region and equal scores at different lengths.
	words := []string{"a", "b"}
	for i := 0; i < 14; i++ {
		words = append(words, words[i]+"a", words[i]+"b")
	}
	for _, needle := range words {
		for _, name := range words {
			best, count, want := 9, 0, ""
			for a := range name {
				for end := a + 1; end <= len(name); end++ {
					d := distance(needle, name[a:end])
					if d < best {
						best, count, want = d, 0, name[:a]+"X"+name[end:]
					}
					if d == best {
						count++
					}
				}
			}
			for k := 0; k <= 2; k++ {
				s := Step{Find: needle, Replace: "X", MaxDist: k, ThresholdSet: true}
				expected := want
				if best > k || count != 1 {
					expected = name
				}
				if got, err := s.fuzzy(name); err != nil || got != expected {
					t.Fatalf("%q in %q k=%d: got %q, want %q", needle, name, k, got, expected)
				}
			}
		}
	}
}

func distance(a, b string) int {
	if a == "" || b == "" {
		return len(a) + len(b)
	}
	if a[0] == b[0] {
		return distance(a[1:], b[1:])
	}
	return 1 + min(distance(a[1:], b), distance(a, b[1:]), distance(a[1:], b[1:]))
}

func TestCanceledEdits(t *testing.T) {
	check(t, "a.txt", "a.txt", Unapplied, Step{Op: "prefix", Text: "x"}, Step{Op: "remove", Count: 1})
}

func TestNumberRestoresName(t *testing.T) {
	got, err := Plan([]string{"a (1)"}, []string{"a"}, []Step{{Op: "find-replace", Find: " (1)"}, {Op: "number"}}, Options{})
	if err != nil || len(got) != 1 || got[0] != (Result{In: "a (1)", Out: "a (1)", Status: Unapplied}) {
		t.Fatal(got, err)
	}
}

func TestOversizeTemplate(t *testing.T) {
	got, err := Plan([]string{strings.Repeat("a", 250)}, nil, []Step{{Op: "template", Template: strings.Repeat("{name:upper}", 100)}}, Options{})
	if err != ErrBadStep || got != nil {
		t.Fatalf("got %d rows, error %v", len(got), err)
	}
}

func BenchmarkTemplateWork(b *testing.B) {
	names := make([]string, 10)
	for i := range names {
		names[i] = strings.Repeat("a", 250)
	}
	for _, tc := range []struct {
		label  string
		fields int
	}{{"overflow", 80}, {"oversize", 100}} {
		steps := []Step{{Op: "template", Template: strings.Repeat("{name:upper}", tc.fields)}}
		b.Run(tc.label, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				Plan(names, nil, steps, Options{})
			}
		})
	}
}

func TestRulePreflight(t *testing.T) {
	text := strings.Repeat("界", 85)
	pattern := strings.Repeat("x", MaxTemplateBytes)
	for _, step := range []Step{
		{Op: "prefix", Text: text + "x"},
		{Op: "find-replace", Find: "x", Replace: text + "x"},
		{Op: "find-replace", Find: strings.Repeat("a", MaxFindBytes+1)},
		{Op: "extension", Action: "set", Extension: text},
		{Op: "number", Separator: text + "x"},
		{Op: "number", Width: 256},
		{Op: "template", Template: pattern + "x"},
		{Op: "template", Template: strings.Repeat("a", 256) + "{bad}"},
		{Op: "template", Template: "{i:0256}{n:0q}"},
		{Op: "template", Template: "}"},
		{Op: "suffix", Text: "\xff"},
	} {
		got, err := Plan([]string{"a"}, nil, []Step{{Op: "prefix", Text: "b"}, step}, Options{Sort: true})
		if got != nil || err != ErrBadStep {
			t.Fatalf("%s: got %+v, %v", step.Op, got, err)
		}
	}
	for _, step := range []Step{
		{Op: "prefix", Text: text},
		{Op: "find-replace", Find: strings.Repeat("a", MaxFindBytes), Replace: text},
		{Op: "extension", Action: "set", Extension: strings.Repeat("x", 254)},
		{Op: "number", Width: 255, Separator: text},
		{Op: "template", Template: pattern},
	} {
		if _, err := Plan(nil, nil, []Step{step}, Options{Version: RuleVersion}); err != nil {
			t.Fatalf("%s: %v", step.Op, err)
		}
	}
	steps := slices.Repeat([]Step{{Op: "template", Template: "{name}"}}, MaxSteps)
	check(t, "é", "é", Unapplied, steps...)
	if got, err := Plan(nil, nil, append(steps, steps[0]), Options{}); got != nil || err != ErrBadStep {
		t.Fatal(got, err)
	}
	for _, v := range []int{-1, RuleVersion + 1} {
		if got, err := Plan(nil, nil, nil, Options{Version: v}); got != nil || err != ErrBadStep {
			t.Fatal(got, err)
		}
	}
}

func TestFinalStatusAndOrder(t *testing.T) {
	strip := Step{Op: "find-replace", Find: "copy of "}
	number := Step{Op: "number"}
	for _, tc := range []struct {
		names  []string
		sorted bool
		want   []string
	}{
		{[]string{"copy of report.txt", "report.txt"}, false, []string{"report.txt", "report (1).txt"}},
		{[]string{"report.txt", "copy of report.txt"}, false, []string{"report.txt", "report (1).txt"}},
		{[]string{"report.txt", "copy of report.txt"}, true, []string{"report (1).txt", "report.txt"}},
		{[]string{"a", "a", "a (1)"}, false, []string{"a", "a (1)", "a (1) (1)"}},
	} {
		got, err := Plan(tc.names, nil, []Step{strip, number}, Options{Sort: tc.sorted, Version: 1})
		if err != nil || len(got) != len(tc.want) {
			t.Fatal(got, err)
		}
		for i, name := range tc.want {
			status := Unapplied
			if name != tc.names[i] {
				status = Applied
			}
			if got[i] != (Result{In: tc.names[i], Out: name, Status: status}) {
				t.Fatal(tc, got)
			}
		}
	}
}

func TestUnicodeAndRollback(t *testing.T) {
	check(t, "É界.TXT", "é界.txt", Applied, Step{Op: "template", Template: "{name:lower}"})
	check(t, "é界", "é界", Unapplied, Step{Op: "prefix", Text: "λ"}, Step{Op: "remove", Count: 1})
	check(t, "é", "é", Refused, Step{Op: "template", Template: "{i:0256}"})
	full := strings.Repeat("界", 85)
	check(t, full, full, Refused, Step{Op: "template", Template: "{name}{name:upper}"})
	got, err := Plan([]string{full}, []string{full}, []Step{{Op: "number"}}, Options{})
	if err != nil || len(got) != 1 || got[0] != (Result{In: full, Out: full, Status: Refused, Reason: "numbered name unavailable"}) {
		t.Fatal(got, err)
	}
	got, err = Plan([]string{"a", "xa"}, []string{"xxa"}, []Step{{Op: "prefix", Text: "x"}}, Options{})
	if err != nil || len(got) != 2 || got[0].Reason != "source retained" || got[1].Reason != "name collision" {
		t.Fatal(got, err)
	}
	for _, r := range got {
		if r.Out != r.In || r.Status != Refused {
			t.Fatal(r)
		}
	}
}
