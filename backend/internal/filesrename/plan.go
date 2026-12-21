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

type Options struct{ Sort bool }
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
	switch s.Op {
	case "prefix", "suffix", "insert":
		return s.Text != ""
	case "remove":
		return s.Count > 0
	case "extension":
		return s.Action == "remove" || s.Action == "set" && s.Extension != "" && s.Extension[0] != '.'
	case "number":
		return s.Start >= 0 && s.Width >= 0
	case "template":
		_, err := render(s.Template, "", 0, 0)
		return err != ErrBadStep
	case "find-replace":
		if s.Find == "" || !utf8.ValidString(s.Find) {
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
		if len(text) > 255 {
			return "", ErrBadName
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
		if len(s.Extension) > 254 {
			return "", ErrBadName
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
		return render(s.Template, name, i, n)
	}
	return "", ErrBadStep
}

func (r *Result) refuse(reason string) { r.Out, r.Status, r.Reason = r.In, Refused, reason }

// Plan validates the entire pipeline first. A refusal rolls back that source.
// Without numbering an unchanged source may keep its occupied name. Numbering
// explicitly treats occupied entries as copies, even for unchanged sources.
func Plan(names, occupied []string, steps []Step, o Options) ([]Result, error) {
	var number *Step
	for j, s := range steps {
		if !s.valid() {
			return nil, ErrBadStep
		}
		if s.Op == "number" {
			if j != len(steps)-1 {
				return nil, ErrBadStep
			}
			number = &s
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
			if out != r.Out {
				r.Status = Applied
				r.Out = out
			}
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
				r.Out, r.Status = out, Applied
			} else {
				r.refuse("numbered name unavailable")
			}
		}
		if r.Status != Refused {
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
	if len(sep) > 255 || s.Width > 255 {
		return "", false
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
