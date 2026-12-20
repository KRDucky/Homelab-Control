// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package composeinfo

import (
	"errors"
	"fmt"
	"sort"
	"strings"
)

// envLine is one parsed .env line. Value is the decoded value; Raw is the
// line as written. Continuation lines of a multi-line quoted value belong to
// the variable that opened the quote (Owner is its index).
type envLine struct {
	Raw       string
	Kind      string // var, comment, blank, other, cont
	Key       string
	Value     string
	Export    bool
	Multiline bool
	Owner     int
}

// EnvDoc is a parsed .env file. Lines keep the original text, so an edit
// changes only the lines of the keys it names.
type EnvDoc struct {
	lines    []envLine
	trailing bool // the file ended with a newline
}

// ParseEnv parses .env the way Compose reads it closely enough to mask and
// edit single-line values: KEY=value, optional "export ", '…' literal and
// "…" escaped values, unquoted values ending at " #". Lines it does not
// understand are kept verbatim and never shown.
func ParseEnv(text string) EnvDoc {
	d := EnvDoc{trailing: text == "" || strings.HasSuffix(text, "\n")}
	text = strings.TrimSuffix(text, "\n")
	if text == "" {
		return d
	}
	raw := strings.Split(text, "\n")
	open := -1     // index of a var whose quoted value is still open
	var quote byte // its quote character
	for i, l := range raw {
		l = strings.TrimSuffix(l, "\r")
		if open >= 0 {
			d.lines = append(d.lines, envLine{Raw: raw[i], Kind: "cont", Owner: open})
			v := &d.lines[open]
			v.Value += "\n" + l
			if closes(l, quote) {
				v.Value = strings.TrimSuffix(strings.TrimRight(v.Value, " \t"), string(quote))
				if quote == '"' {
					v.Value = unescapeDouble(v.Value)
				}
				open = -1
			}
			continue
		}
		t := strings.TrimSpace(l)
		switch {
		case t == "":
			d.lines = append(d.lines, envLine{Raw: raw[i], Kind: "blank"})
			continue
		case strings.HasPrefix(t, "#"):
			d.lines = append(d.lines, envLine{Raw: raw[i], Kind: "comment"})
			continue
		}
		ln := envLine{Raw: raw[i], Kind: "other"}
		body := t
		if rest, ok := strings.CutPrefix(body, "export "); ok {
			body, ln.Export = strings.TrimLeft(rest, " \t"), true
		}
		k, v, ok := strings.Cut(body, "=")
		k = strings.TrimRight(k, " \t")
		if !ok || !ValidEnvKey(k) {
			d.lines = append(d.lines, ln)
			continue
		}
		ln.Kind, ln.Key = "var", k
		v = strings.TrimLeft(v, " \t")
		switch {
		case strings.HasPrefix(v, "'"):
			if end := strings.IndexByte(v[1:], '\''); end >= 0 {
				ln.Value = v[1 : 1+end]
			} else {
				ln.Value, ln.Multiline, open, quote = v[1:], true, len(d.lines), '\''
			}
		case strings.HasPrefix(v, `"`):
			if end := closingDouble(v[1:]); end >= 0 {
				ln.Value = unescapeDouble(v[1 : 1+end])
			} else {
				ln.Value, ln.Multiline, open, quote = v[1:], true, len(d.lines), '"'
			}
		default:
			if i := strings.Index(v, " #"); i >= 0 {
				v = v[:i]
			}
			ln.Value = strings.TrimSpace(v)
		}
		d.lines = append(d.lines, ln)
	}
	return d
}

func closes(l string, q byte) bool {
	if q == '\'' {
		return strings.IndexByte(l, '\'') >= 0
	}
	return closingDouble(l) >= 0
}

// closingDouble finds the first unescaped double quote.
func closingDouble(s string) int {
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '"':
			return i
		}
	}
	return -1
}

func unescapeDouble(s string) string {
	r := strings.NewReplacer(`\n`, "\n", `\"`, `"`, `\\`, `\`, `\t`, "\t")
	return r.Replace(s)
}

// View returns the masked entries: keys and line kinds, never values.
func (d EnvDoc) View() []EnvEntry {
	out := []EnvEntry{}
	for i, l := range d.lines {
		switch l.Kind {
		case "cont":
			continue
		case "var":
			out = append(out, EnvEntry{Line: i + 1, Kind: "var", Key: l.Key, Empty: l.Value == "", Multiline: l.Multiline})
		default:
			out = append(out, EnvEntry{Line: i + 1, Kind: l.Kind})
		}
	}
	return out
}

// Lookup returns the value of key (the last definition wins, as in Compose).
func (d EnvDoc) Lookup(key string) (string, bool) {
	v, ok := "", false
	for _, l := range d.lines {
		if l.Kind == "var" && l.Key == key {
			v, ok = l.Value, true
		}
	}
	return v, ok
}

// Secrets returns every value worth masking in output: non-empty values of
// at least four characters, longest first so a value inside another is
// masked by the longer one first.
func (d EnvDoc) Secrets() []string {
	seen := map[string]bool{}
	out := []string{}
	for _, l := range d.lines {
		if l.Kind != "var" {
			continue
		}
		for _, v := range append([]string{l.Value}, strings.Split(l.Value, "\n")...) {
			v = strings.TrimSpace(v)
			if len(v) >= 4 && !seen[v] {
				seen[v] = true
				out = append(out, v)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return len(out[i]) > len(out[j]) })
	return out
}

// Mask is the placeholder for masked values.
const Mask = "••••"

// Redact replaces every secret in s with Mask.
func Redact(s string, secrets []string) string {
	for _, v := range secrets {
		s = strings.ReplaceAll(s, v, Mask)
	}
	return s
}

// formatEnvValue writes a value Compose reads back unchanged: bare when it
// has no special characters, single-quoted (literal) otherwise.
func formatEnvValue(v string) (string, error) {
	if err := validEnvValue(v); err != nil {
		return "", err
	}
	if plainRE.MatchString(v) {
		return v, nil
	}
	return "'" + v + "'", nil
}

// ErrNoChange means an .env edit changes nothing.
var ErrNoChange = errors.New("the change leaves .env as it is")

// Apply sets and removes keys and returns the new file text and the changed
// keys. Keys defined more than once or with multi-line values are refused;
// every other line is kept as written. New keys are appended.
func (d EnvDoc) Apply(set map[string]string, unset []string) (string, []EnvChange, error) {
	count := map[string]int{}
	multi := map[string]bool{}
	for _, l := range d.lines {
		if l.Kind == "var" {
			count[l.Key]++
			multi[l.Key] = multi[l.Key] || l.Multiline
		}
	}
	keys := make([]string, 0, len(set)+len(unset))
	for k := range set {
		keys = append(keys, k)
	}
	keys = append(keys, unset...)
	for _, k := range keys {
		if count[k] > 1 {
			return "", nil, fmt.Errorf("%s is defined more than once in .env; edit it by hand", k)
		}
		if multi[k] {
			return "", nil, fmt.Errorf("%s has a multi-line value; edit it by hand", k)
		}
	}
	remove := map[string]bool{}
	for _, k := range unset {
		if count[k] == 0 {
			return "", nil, fmt.Errorf("%s is not defined in .env", k)
		}
		remove[k] = true
	}
	changes := []EnvChange{}
	done := map[string]bool{}
	var b strings.Builder
	for _, l := range d.lines {
		if l.Kind == "var" && remove[l.Key] {
			changes = append(changes, EnvChange{Key: l.Key, Change: "removed"})
			continue
		}
		if l.Kind == "var" {
			if v, ok := set[l.Key]; ok {
				done[l.Key] = true
				if v != l.Value {
					fv, err := formatEnvValue(v)
					if err != nil {
						return "", nil, fmt.Errorf("%s: %w", l.Key, err)
					}
					prefix := ""
					if l.Export {
						prefix = "export "
					}
					b.WriteString(prefix + l.Key + "=" + fv + "\n")
					changes = append(changes, EnvChange{Key: l.Key, Change: "changed"})
					continue
				}
			}
		}
		b.WriteString(l.Raw + "\n")
	}
	added := []string{}
	for k := range set {
		if !done[k] {
			added = append(added, k)
		}
	}
	sort.Strings(added)
	for _, k := range added {
		fv, err := formatEnvValue(set[k])
		if err != nil {
			return "", nil, fmt.Errorf("%s: %w", k, err)
		}
		b.WriteString(k + "=" + fv + "\n")
		changes = append(changes, EnvChange{Key: k, Change: "added"})
	}
	if len(changes) == 0 {
		return "", nil, ErrNoChange
	}
	sort.Slice(changes, func(i, j int) bool { return changes[i].Key < changes[j].Key })
	out := b.String()
	if !d.trailing && len(added) == 0 && len(d.lines) > 0 {
		out = strings.TrimSuffix(out, "\n")
	}
	return out, changes, nil
}
