// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

// Package composeenv analyses unexpanded Compose projects without running Compose.
package composeenv

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/compose-spec/compose-go/v2/dotenv"

	"homelab-control/backend/internal/composeinfo"
)

const MaxFile = 256 << 10
const MaxEntries = 4096
const mask = "[redacted]"

type Finding struct {
	Severity, Code, File, Key string
	Line                      int
}
type Definition struct {
	Key          string
	Line         int
	Set, Literal bool
}
type entry struct {
	Definition
	start, end, nameStart, valueStart, valueEnd int
	decoded                                     string
}
type Document struct {
	text    string
	raw     bool
	entries []entry
}

func (Document) String() string   { return mask }
func (Document) GoString() string { return mask }
func (d Document) Definitions() []Definition {
	out := make([]Definition, len(d.entries))
	for j, e := range d.entries {
		out[j] = e.Definition
	}
	return out
}

func space(s string) int { return len(s) - len(strings.TrimLeft(s, " \t")) }
func lineEnd(s string, i int) int {
	n := strings.IndexByte(s[i:], '\n')
	if n < 0 {
		return len(s)
	}
	return i + n
}

// Parse imports a document. On syntax errors no partial document is returned.
func Parse(text string, raw bool) (Document, []Finding) {
	d := Document{text: text, raw: raw}
	var findings []Finding
	line := 1
	bad := func(code string) (Document, []Finding) {
		return Document{}, []Finding{{Severity: "error", Code: code, Line: line}}
	}
	if len(text) > MaxFile || !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		return bad("invalid-input")
	}
	seen := map[string]entry{}
	for start := 0; start < len(text); {
		end := lineEnd(text, start)
		body := strings.TrimSuffix(text[start:end], "\r")
		at := space(body)
		body = body[at:]
		if body == "" || body[0] == '#' {
			start = end + 1
			line++
			continue
		}
		if !raw && (strings.HasPrefix(body, "export ") || strings.HasPrefix(body, "export\t")) {
			n := 6 + space(body[6:])
			at += n
			body = body[n:]
		}
		name, v, set := strings.Cut(body, "=")
		key := strings.TrimRight(name, " \t")
		if !composeinfo.ValidEnvKey(key) {
			return bad("invalid-key")
		}
		if len(d.entries) >= MaxEntries {
			return bad("entry-limit")
		}
		e := entry{Definition: Definition{key, line, set, raw}, start: start, nameStart: start + at}
		e.valueStart = e.nameStart + len(key)
		e.valueEnd = e.valueStart
		if set {
			e.valueStart = e.nameStart + len(name) + 1
			if !raw {
				n := space(v)
				e.valueStart += n
				v = v[n:]
			}
			switch {
			case raw:
				e.decoded = v
				e.valueEnd = e.valueStart + len(v)
			case len(v) > 0 && (v[0] == '\'' || v[0] == '"'):
				q := v[0]
				e.Literal = q == '\''
				var b strings.Builder
				i := e.valueStart + 1
				for ; i < len(text) && text[i] != q; i++ {
					ch := text[i]
					if ch == '\r' && i+1 < len(text) && text[i+1] == '\n' {
						continue
					}
					if ch == '\\' && i+1 < len(text) {
						next := text[i+1]
						if next == q || next == '\\' {
							i++
							ch = next
						} else if q == '"' {
							switch next {
							case 'n':
								ch = '\n'
								i++
							case 't':
								ch = '\t'
								i++
							case 'r':
								ch = '\r'
								i++
							case '$':
								b.WriteByte('$')
								ch = '$'
								i++
							}
						}
					}
					b.WriteByte(ch)
				}
				if i == len(text) {
					return bad("unterminated-quote")
				}
				e.decoded = b.String()
				e.valueEnd = i + 1
				end = lineEnd(text, i+1)
				tail := strings.TrimSpace(text[i+1 : end])
				if tail != "" && tail[0] != '#' {
					return bad("quote-tail")
				}
			default:
				for j := 0; j < len(v); j++ {
					if v[j] == '#' && e.valueStart+j > 0 && strings.ContainsAny(text[e.valueStart+j-1:e.valueStart+j], " \t") {
						v = v[:j]
						break
					}
				}
				e.decoded = strings.TrimRight(v, " \t")
				e.valueEnd = e.valueStart + len(e.decoded)
			}
		}
		e.end = min(end+1, len(text))
		// Delegate literal decoding to Compose. Expressions take the bounded,
		// source-aware path below so upstream warnings cannot reach process logs.
		if !raw && set && (e.Literal || !strings.Contains(text[e.valueStart:e.valueEnd], "$")) {
			parsed, err := dotenv.UnmarshalWithLookup(text[start:e.end], nil)
			if err != nil {
				return bad("invalid-value")
			}
			var ok bool
			e.decoded, ok = parsed[key]
			if !ok {
				return bad("invalid-value")
			}
		}
		if old, ok := seen[key]; ok {
			findings = append(findings, Finding{"warning", "duplicate", "", key, line})
			if old.decoded != e.decoded || old.Set != set || old.Literal != e.Literal {
				findings = append(findings, Finding{"warning", "conflict", "", key, line})
			}
		}
		seen[key] = e
		d.entries = append(d.entries, e)
		line += strings.Count(text[start:e.end], "\n")
		start = e.end
	}
	return d, findings
}

// Export masks every assignment and drops comments unless reveal is explicit.
func (d Document) Export(reveal bool) string {
	if reveal {
		return d.text
	}
	var b strings.Builder
	for _, e := range d.entries {
		b.WriteString(e.Key)
		if e.Set {
			b.WriteString("=" + mask)
		}
		b.WriteByte('\n')
	}
	return b.String()
}

type Edit struct{ Op, Key, NewKey, Value string }

func (Edit) String() string   { return mask }
func (Edit) GoString() string { return mask }

type Change struct{ File, Key, Kind string }

var invalid = errors.New("invalid or ambiguous environment edit")

// Propose applies one literal edit in memory and returns a value-free diff.
func (d Document) Propose(x Edit) (Document, Change, error) {
	fail := func() (Document, Change, error) { return d, Change{}, invalid }
	if !composeinfo.ValidEnvKey(x.Key) || len(x.Value) > MaxFile {
		return fail()
	}
	var target *entry
	for j, e := range d.entries {
		if e.Key == x.Key {
			if target != nil {
				return fail()
			}
			target = &d.entries[j]
		}
		if x.Op == "rename" && e.Key == x.NewKey {
			return fail()
		}
	}
	value := x.Value
	if d.raw {
		if strings.ContainsAny(value, "\r\n") {
			return fail()
		}
	} else {
		value = "\"" + strings.NewReplacer("\\", "\\\\", "\"", "\\\"", "\n", "\\n", "\r", "\\r", "\t", "\\t", "$", "$$").Replace(value) + "\""
	}
	start, end := len(d.text), len(d.text)
	if x.Op == "add" {
		if target != nil {
			return fail()
		}
		nl := "\n"
		if strings.Contains(d.text, "\r\n") {
			nl = "\r\n"
		}
		value = x.Key + "=" + value
		if start > 0 && !strings.HasSuffix(d.text, "\n") {
			value = nl + value
		} else {
			value += nl
		}
	} else {
		if target == nil {
			return fail()
		}
		switch x.Op {
		case "rename":
			if !composeinfo.ValidEnvKey(x.NewKey) {
				return fail()
			}
			start = target.nameStart
			end = start + len(x.Key)
			value = x.NewKey
		case "update":
			start, end = target.valueStart, target.valueEnd
			if !target.Set {
				value = "=" + value
			}
			if end < len(d.text) && d.text[end] == '#' {
				value += " "
			}
		case "remove":
			start, end, value = target.start, target.end, ""
		default:
			return fail()
		}
	}
	next, issues := Parse(d.text[:start]+value+d.text[end:], d.raw)
	if len(issues) > 0 && issues[0].Severity == "error" {
		return fail()
	}
	return next, Change{Key: x.Key, Kind: x.Op}, nil
}

// Compare reports a three-way diff. Inputs are immutable snapshots keyed by project path.
func Compare(base, local, incoming map[string]Document) []Change {
	var out []Change
	paths := map[string]bool{}
	for _, files := range []map[string]Document{base, local, incoming} {
		for p := range files {
			paths[p] = true
		}
	}
	for _, p := range slices.Sorted(maps.Keys(paths)) {
		b, bok := base[p]
		l, lok := local[p]
		n, nok := incoming[p]
		add := func(k, kind string) { out = append(out, Change{p, k, kind}) }
		if !bok && nok {
			add("", "new-file")
		}
		if bok && !nok {
			add("", "removed-file")
		}
		if lok && l.text != b.text && n.text != b.text && l.text != n.text {
			add("", "file-conflict")
		}
		keys := map[string]bool{}
		versions := [3]map[string]string{}
		refs := [3]map[string][]string{}
		for i, d := range []Document{b, l, n} {
			versions[i] = map[string]string{}
			refs[i] = map[string][]string{}
			for _, e := range d.entries {
				keys[e.Key] = true
				versions[i][e.Key] = d.text[e.nameStart+len(e.Key) : e.valueEnd]
				if !e.Set {
					versions[i][e.Key] = "unset"
				}
				if !e.Literal {
					refs[i][e.Key] = refNames(e.decoded)
				}
			}
		}
		for _, k := range slices.Sorted(maps.Keys(keys)) {
			old, here, next := versions[0][k], versions[1][k], versions[2][k]
			if here != old {
				add(k, "local-override")
			}
			if next == old {
				continue
			}
			switch {
			case old == "":
				add(k, "added")
			case next == "":
				add(k, "removed")
			default:
				add(k, "changed-default")
				if !slices.Equal(refs[0][k], refs[2][k]) {
					add(k, "changed-references")
				}
			}
			if here != old && here != next {
				add(k, "conflict")
			}
		}
	}
	return out
}

// CompareReferences compares Compose and dotenv usage without revealing operands.
func CompareReferences(before, after Result) []Change {
	type usage struct{ file, key, op string }
	counts := map[usage]int{}
	for _, r := range before.References {
		counts[usage{r.File, r.Key, r.Operator}]--
	}
	for _, r := range after.References {
		counts[usage{r.File, r.Key, r.Operator}]++
	}
	var out []Change
	for u, n := range counts {
		if n == 0 {
			continue
		}
		kind := "reference-added"
		if n < 0 {
			kind = "reference-removed"
		}
		out = append(out, Change{u.file, u.key, kind})
	}
	slices.SortFunc(out, func(a, b Change) int {
		if a.File != b.File {
			return strings.Compare(a.File, b.File)
		}
		if a.Key != b.Key {
			return strings.Compare(a.Key, b.Key)
		}
		return strings.Compare(a.Kind, b.Kind)
	})
	return out
}
