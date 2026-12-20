// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package composeenv

import (
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/compose-spec/compose-go/v2/template"

	"homelab-control/backend/internal/composeinfo"
)

type Value struct {
	Text, Source   string
	Line           int
	Set, Sensitive bool
}
type Values map[string]Value
type Reference struct {
	Key, File string
	Line      int
	Operator  string
	Evaluated bool
}

var builtin = regexp.MustCompile("(?i)pass(word|wd)?|secret|token|api[_-]?key|private[_-]?key|credential|database_url|db_url|dsn|access[_-]?key|auth")

func (a *analysis) sensitive(key string) bool {
	if builtin.MatchString(key) || a.opts.SecretKeys[key] {
		return true
	}
	for _, s := range a.opts.SecretPatterns {
		if strings.Contains(strings.ToUpper(key), strings.ToUpper(s)) {
			return true
		}
	}
	return false
}
func (a *analysis) issue(level, code, file, key string, line int) {
	if len(a.Findings) >= MaxEntries {
		a.limit()
		return
	}
	a.Findings = append(a.Findings, Finding{level, code, file, key, line})
	if level == "error" {
		a.Valid = false
	}
}
func (a *analysis) limit() {
	if !a.stopped {
		a.stopped = true
		a.Valid = false
		a.Findings = append(a.Findings, Finding{Severity: "error", Code: "limit"})
	}
}

func nameChar(c byte, first bool) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || !first && c >= '0' && c <= '9'
}

func refNames(s string) []string {
	var keys []string
	for j := 0; j+1 < len(s); j++ {
		if s[j] != '$' {
			continue
		}
		if s[j+1] == '$' {
			j++
			continue
		}
		i := j + 1
		if s[i] == '{' {
			i++
		}
		end := i
		for end < len(s) && nameChar(s[end], end == i) {
			end++
		}
		if end > i {
			keys = append(keys, s[i:end])
		}
	}
	return keys
}

// expand parses even inactive branches but only looks up evaluated references.
func (a *analysis) expand(s string, vars Values, file string, line, depth int, active bool) (string, bool) {
	if depth > 24 || a.stopped {
		a.limit()
		return "", false
	}
	var b strings.Builder
	secret := false
	write := func(v string) {
		if !active {
			return
		}
		if len(v) > MaxFile-b.Len() || len(v) > a.remaining {
			a.limit()
			return
		}
		a.remaining -= len(v)
		b.WriteString(v)
	}
	for len(s) > 0 && !a.stopped {
		j := strings.IndexByte(s, '$')
		if j < 0 {
			write(s)
			break
		}
		write(s[:j])
		s = s[j+1:]
		if strings.HasPrefix(s, "$") {
			write("$")
			s = s[1:]
			continue
		}
		brace := strings.HasPrefix(s, "{")
		if brace {
			s = s[1:]
		}
		n := 0
		for n < len(s) && nameChar(s[n], n == 0) {
			n++
		}
		if !brace && n == 0 {
			write("$")
			continue
		}
		key := s[:n]
		s = s[n:]
		if !composeinfo.ValidEnvKey(key) {
			a.issue("error", "invalid-expression", file, "", line)
			break
		}
		op, arg := "", ""
		if brace {
			level := 1
			i := 0
			for ; i < len(s); i++ {
				if s[i] == '{' {
					level++
				}
				if s[i] == '}' {
					level--
					if level == 0 {
						break
					}
				}
			}
			if level != 0 {
				a.issue("error", "invalid-expression", file, key, line)
				break
			}
			part := s[:i]
			s = s[i+1:]
			if part != "" {
				for _, candidate := range []string{":-", ":?", ":+", "-", "?", "+"} {
					if strings.HasPrefix(part, candidate) {
						op = candidate
						arg = part[len(op):]
						break
					}
				}
				if op == "" {
					a.issue("error", "unsupported-expression", file, key, line)
					continue
				}
			}
		}
		if len(a.References) >= MaxEntries {
			a.limit()
			break
		}
		a.References = append(a.References, Reference{key, file, line, op, active})
		v := vars[key]
		present := v.Set && (!strings.HasPrefix(op, ":") || v.Text != "")
		use := strings.HasSuffix(op, "-") && !present || strings.HasSuffix(op, "+") && present
		if active {
			a.used[key] = true
			secret = secret || v.Sensitive || a.sensitive(key)
			switch {
			case op == "" && !present:
				a.issue("warning", "unresolved", file, key, line)
			case strings.HasSuffix(op, "?") && !present:
				a.issue("error", "required", file, key, line)
			case strings.HasSuffix(op, "-") && !present:
				a.issue("info", "default", file, key, line)

			}
		}
		if arg != "" {
			text, hidden := a.expand(arg, vars, file, line, depth+1, active && use)
			if use {
				write(text)
				secret = secret || hidden
			}
		}
		// Pass just one expression at a time. Compose recursively re-enters its
		// logging defaults for nested substitutions, so handle operands above.
		if active && !use {
			result, err := template.SubstituteWithOptions("${"+key+op+"}", func(k string) (string, bool) { return v.Text, v.Set }, template.WithoutLogging)
			if err == nil {
				write(result)
			} else if !strings.HasSuffix(op, "?") {
				a.issue("error", "invalid-expression", file, key, line)
			}
		}
	}
	return b.String(), secret
}

func (a *analysis) apply(d Document, file string, dest, upper Values) {
	scope := maps.Clone(dest)
	maps.Copy(scope, upper)
	// Sequential dotenv lookup never recursively resolves a forward reference.
	// Keep evaluated missing edges for diagnostics only.
	edges := map[string][]string{}
	firstLine := map[string]int{}
	for _, e := range d.entries {
		if a.stopped {
			return
		}
		key := e.Key
		v := Value{e.decoded, file, e.Line, e.Set, a.sensitive(key)}
		if !e.Set {
			if current, ok := scope[key]; ok {
				v = current
				a.used[key] = true
			}
		} else if !e.Literal {
			before := len(a.References)
			text, hidden := a.expand(v.Text, scope, file, e.Line, 0, true)
			for _, ref := range a.References[before:] {
				if ref.Evaluated && ref.Operator == "" && (!scope[ref.Key].Set || firstLine[ref.Key] != 0) {
					edges[key] = append(edges[key], ref.Key)
					firstLine[key] = e.Line
				}
			}
			v.Text = text
			v.Sensitive = v.Sensitive || hidden
		}
		if prev, ok := dest[key]; ok && prev.Source != file && prev.Source != "image" && prev.Text != v.Text {
			a.issue("info", "overridden", file, key, e.Line)
		}
		dest[key] = v
		if _, ok := upper[key]; !ok {
			scope[key] = v
		}
	}
	state := map[string]byte{}
	var visit func(string)
	visit = func(k string) {
		if state[k] == 1 {
			a.issue("warning", "circular-reference", file, k, firstLine[k])
			return
		}
		if state[k] == 2 {
			return
		}
		state[k] = 1
		for _, next := range edges[k] {
			visit(next)
		}
		state[k] = 2
	}
	for _, k := range slices.Sorted(maps.Keys(edges)) {
		visit(k)
	}
}

func (a *analysis) finish() {
	for _, k := range slices.Sorted(maps.Keys(a.Interpolation)) {
		if v := a.Interpolation[k]; v.Source != "shell" && !a.used[k] {
			a.issue("info", "unused", v.Source, k, v.Line)
		}
	}
	redact := func(m Values) {
		for k, v := range m {
			if v.Sensitive && v.Set && !a.opts.Reveal {
				v.Text = mask
				m[k] = v
			}
		}
	}
	redact(a.Interpolation)
	for _, m := range a.Services {
		redact(m)
	}
}
