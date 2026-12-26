// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

// Package filesrename previews single-segment names without touching storage.
// Uniqueness applies to accepted outputs within the supplied batch and occupied
// set only. A preview cannot authorize a write or guarantee availability later.
package filesrename

import (
	"strings"
	"unicode/utf8"
)

type Op string
type MatchMode string
type ExtAction string
type Status string

const (
	Applied   Status = "applied"
	Unapplied Status = "unapplied"
	Refused   Status = "refused"
)

type problem string

func (p problem) Error() string { return string(p) }

const (
	ErrBadStep problem = "invalid rename step"
	ErrBadName problem = "invalid filename"
)

// Version 1 bounds rule work before any batch allocation. Sizes are UTF-8 bytes.
// A fuzzy needle may be longer than a valid filename by the edit distance.
const (
	RuleVersion      = 1
	MaxSteps         = 32
	MaxTextBytes     = 255
	MaxTemplateBytes = 1024
	MaxFindBytes     = 1024
)

// Step describes one operation. Prefix, suffix and insert use Text. Insert
// and remove use a zero-based rune Position. Remove deletes Count runes.
// Extension uses Action "set" (Extension without a dot) or "remove".
// Find-replace uses Find and Replace. Mode defaults to "literal" (all
// matches unless FirstOnly). "fuzzy" requires a unique best region within
// MaxDist (0..2) and Threshold (0..1). Ties leave the name unchanged.
//
// Template fields are {name}, {stem}, {ext} (including its dot), {i}
// (one-based input index) and {n} (one-based assignment rank, including
// refused rows). Use {{ and }} for literal braces, :upper or :lower for
// simple Unicode case conversion, and e.g. {n:03} for zero padding.
// Number must be last. Only on collision, it inserts Separator (default
// space) and a parenthesized counter before the extension. The counter
// starts at max(1, Start), padded to Width, and skips reserved names.
//
// Text, Replace and Separator allow MaxTextBytes, Extension 254 bytes,
// Find MaxFindBytes and Template MaxTemplateBytes. Width is at most 255.
type Step struct {
	Op              Op
	Find, Replace   string
	Mode            MatchMode
	FirstOnly       bool
	MaxDist         int
	Threshold       float64
	ThresholdSet    bool // Set true with Threshold=0 to disable the default 0.8 gate.
	Text            string
	Position, Count int // Whole-name rune offsets may split a grapheme.
	Extension       string
	Action          ExtAction
	Separator       string
	Start, Width    int
	Template        string
}

type Options struct {
	// Sort assigns ranks and numbers in stable byte order of source names.
	Sort bool
	// Version zero selects version 1 for existing callers.
	Version int
}
type Result struct {
	In, Out string
	Status  Status
	Reason  string
}

func validName(s string) error {
	if len(s) == 0 || len(s) > 255 || s == "." || s == ".." || strings.ContainsAny(s, "/\\\x00") || !utf8.ValidString(s) {
		return ErrBadName
	}
	return nil
}

func (s Step) valid() bool {
	if len(s.Template) > MaxTemplateBytes || len(s.Find) > MaxFindBytes ||
		len(s.Text) > MaxTextBytes || len(s.Replace) > MaxTextBytes || len(s.Extension) > 254 || len(s.Separator) > MaxTextBytes {
		return false
	}
	for _, text := range [...]string{s.Template, s.Find, s.Text, s.Replace, s.Extension, s.Separator} {
		if !utf8.ValidString(text) {
			return false
		}
	}
	switch s.Op {
	case "prefix", "suffix", "insert":
		return s.Text != ""
	case "remove":
		return s.Count > 0
	case "extension":
		return s.Action == "remove" || s.Action == "set" && s.Extension != "" && s.Extension[0] != '.'
	case "number":
		return s.Start >= 0 && s.Width >= 0 && s.Width <= 255
	case "template":
		_, err := render(s.Template, "", 0, 0, true)
		return err == nil
	case "find-replace":
		if s.Find == "" {
			return false
		}
		return s.Mode == "" || s.Mode == "literal" || s.Mode == "fuzzy" && s.MaxDist >= 0 && s.MaxDist <= 2 && s.Threshold >= 0 && s.Threshold <= 1
	}
	return false
}

// split retains the dot in ext. A trailing dot denotes an empty extension.
// A dot at index zero alone does not start an extension.
func split(name string) (string, string) {
	if i := strings.LastIndexByte(name, '.'); i > 0 {
		return name[:i], name[i:]
	}
	return name, ""
}

func (s Step) apply(name string, i, n int) (string, error) {
	switch s.Op {
	case "prefix", "suffix", "insert", "remove":
		pos, count := s.Position, 0
		text := s.Text
		switch s.Op {
		case "prefix":
			pos = 0
		case "suffix":
			pos = utf8.RuneCountInString(name)
		case "remove":
			count, text = s.Count, ""
		}
		r := []rune(name)
		if pos < 0 || pos > len(r) || count > len(r)-pos {
			return "", problem("range outside name")
		}
		return string(r[:pos]) + text + string(r[pos+count:]), nil
	case "extension":
		stem, ext := split(name)
		if s.Action == "remove" {
			if ext == "" {
				return name, nil
			}
			return stem, nil
		}
		return stem + "." + s.Extension, nil
	case "find-replace":
		if s.Mode == "fuzzy" {
			return s.fuzzy(name)
		}
		matches := strings.Count(name, s.Find)
		if matches == 0 {
			return name, nil
		}
		if s.FirstOnly {
			matches = 1
		}
		if len(s.Replace) > (255-len(name))/matches+len(s.Find) {
			return "", ErrBadName
		}
		return strings.Replace(name, s.Find, s.Replace, matches), nil
	case "template":
		return render(s.Template, name, i, n, false)
	}
	return "", ErrBadStep
}

func (r *Result) refuse(reason string) { r.Out, r.Status, r.Reason = r.In, Refused, reason }

// Plan accepts at most MaxSteps and returns nil, ErrBadStep for invalid rules
// or versions before processing rows. Callers bound names and occupied counts.
// Bound fuzzy work across the batch as each fuzzy step scans each viable name.
//
// Normally, occupied lists only names outside the supplied batch. Include
// a batch name only to reserve it deliberately. With numbering, even an
// unchanged source must then find a numbered alternative. Without numbering,
// an unchanged source may keep its reserved name.
//
// In version 1, slash, backslash and NUL in otherwise valid rule text cause
// row refusals only when emitted, including in intermediate names. An unsafe
// separator matters only on collision and yields "numbered name unavailable".
// A refused row keeps its source. If this reclaims an earlier target, Plan
// refuses that assignment and its dependents without retrying numbering.
// Applied means the final name differs.
// Results stay in input order. With numbering, occupied and earlier assigned
// names win, even if a later source was untouched. No prior match is needed.
// Without numbering, input order decides competing claims even with Sort.
func Plan(names, occupied []string, steps []Step, o Options) ([]Result, error) {
	if len(steps) > MaxSteps || (o.Version != 0 && o.Version != RuleVersion) {
		return nil, ErrBadStep
	}
	var number *Step
	for j := range steps {
		s := &steps[j]
		if !s.valid() {
			return nil, ErrBadStep
		}
		if s.Op == "number" {
			if j != len(steps)-1 {
				return nil, ErrBadStep
			}
			number = s
			steps = steps[:j]
		}
	}
	order := make([]int, len(names))
	for i := range order {
		order[i] = i
	}
	if o.Sort {
		sortOrder(names, order, make([]int, len(order)))
	}
	results := make([]Result, len(names))
	used := make(map[string]bool, len(occupied))
	for _, name := range occupied {
		used[name] = true
	}
	for rank, i := range order {
		name := names[i]
		r := &results[i]
		*r = Result{In: name, Out: name, Status: Unapplied}
		if validName(name) != nil {
			r.refuse(ErrBadName.Error())
		}
		for _, step := range steps {
			if r.Status == Refused {
				break
			}
			out, err := step.apply(r.Out, i+1, rank+1)
			if err != nil {
				r.refuse(err.Error())
				break
			}
			if validName(out) != nil {
				r.refuse(ErrBadName.Error())
				break
			}
			r.Out = out
		}
		if r.Status == Refused || (number == nil && r.In == r.Out) {
			used[name] = true
		}
	}

	owners := make(map[string]int, len(names))
	next := make(map[string]int)
	// Sorting only changes counters, never collision priority without numbering.
	if number == nil {
		for i := range order {
			order[i] = i
		}
	}
	for _, i := range order {
		r := &results[i]
		if r.Status == Refused {
			continue
		}
		_, taken := owners[r.Out]
		if taken || used[r.Out] && (number != nil || r.In != r.Out) {
			if number == nil {
				r.refuse("name collision")
			} else if out, ok := number.available(r.Out, used, next); ok {
				r.Out = out
			} else {
				r.refuse("numbered name unavailable")
			}
		}
		if r.Status != Refused {
			if r.Out != r.In {
				r.Status = Applied
			}
			used[r.Out] = true
			owners[r.Out] = i
			continue
		}
		// A rollback can reclaim an earlier target, including a chain of targets.
		for source := r.In; ; {
			used[source] = true
			j, exists := owners[source]
			if !exists || results[j].In == source {
				break
			}
			delete(owners, source)
			results[j].refuse("source retained")
			source = results[j].In
		}
	}
	return results, nil
}

func (s Step) available(name string, used map[string]bool, next map[string]int) (string, bool) {
	sep := s.Separator
	if sep == "" {
		sep = " "
	}
	stem, ext := split(name)
	for n := max(1, s.Start, next[name]); n > 0; n++ {
		out := stem + sep + "(" + decimal(n, s.Width) + ")" + ext
		if validName(out) != nil {
			return "", false
		}
		if !used[out] {
			next[name] = n + 1
			return out, true
		}
	}
	return "", false
}

// Stable merge by original name, preserving the input slices and result order.
func sortOrder(names []string, a, tmp []int) {
	if len(a) < 2 {
		return
	}
	m := len(a) / 2
	sortOrder(names, a[:m], tmp)
	sortOrder(names, a[m:], tmp)
	l, r := 0, m
	for i := range a {
		if r == len(a) || l < m && names[a[l]] <= names[a[r]] {
			tmp[i] = a[l]
			l++
		} else {
			tmp[i] = a[r]
			r++
		}
	}
	copy(a, tmp)
}
