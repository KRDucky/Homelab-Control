// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package composeenv

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/compose-spec/compose-go/v2/dotenv"
)

func project(t testing.TB, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for p, s := range files {
		file := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}
func has(r Result, code string) bool {
	return slices.ContainsFunc(r.Findings, func(x Finding) bool { return x.Code == code })
}

func TestExpressions(t *testing.T) {
	for _, tc := range []struct {
		expr, want string
		valid      bool
	}{
		{"$A", "hi", true}, {"${A}", "hi", true}, {"${M:-fallback}", "fallback", true}, {"${E-default}", "", true},
		{"${E:-default}", "default", true}, {"${M-$A}", "hi", true}, {"${M:-${A:+yes}}", "yes", true},
		{"${A+one}", "one", true}, {"${E+one}", "one", true}, {"${E:+one}", "", true},
		{"${A:?bad}", "hi", true}, {"${E?bad}", "", true}, {"${M?bad}", "", false}, {"${E:?bad}", "", false},
		{"${A:-${M?bad}}", "hi", true}, {"$$A $${A}", "$A ${A}", true}, {"${BAD", "", false}, {"${A/foo/bar}", "", false},
		{"$(echo test)", "$(echo test)", true}, {"$9", "$9", true},
	} {
		t.Run(tc.expr, func(t *testing.T) {
			root := project(t, map[string]string{".env": "A=hi\nE=\nX=" + tc.expr})
			r := Analyze(root, Options{})
			if r.Valid != tc.valid || r.Interpolation["X"].Text != tc.want {
				t.Fatal(r)
			}
		})
	}
}
func TestCompose(t *testing.T) {
	r := Analyze("testdata", Options{Shell: map[string]string{"TAG": "shell"}, Images: map[string]map[string]string{"app": {"KEEP": "image", "X": "image", "GONE": "image"}}})
	if !r.Valid || len(r.Services) != 2 || !has(r, "default") || !has(r, "unused") {
		t.Fatal(r)
	}
	for k, want := range map[string]string{"X": "shell", "KEEP": "image", "FROM_FILE": "later", "RAW": "\"$TAG\" # data", "EMPTY": "", "COPY": mask} {
		if v := r.Services["app"][k]; !v.Set || v.Text != want {
			t.Errorf("%s: %+v", k, v)
		}
	}
	if r.Services["app"]["GONE"].Set || r.Services["child"]["NAME"].Text != "from-include" {
		t.Fatal(r)
	}
	if r.Services["app"]["FROM_FILE"].Source != "nested/later" || r.Services["app"]["X"].Line == 0 {
		t.Fatal(r)
	}
	if strings.Contains(fmt.Sprintf("%+v", r), "secret-marker") {
		t.Fatal("secret leaked")
	}
	for _, ref := range r.References {
		if ref.Key == "IGNORED" || ref.Key == "ESCAPED" {
			t.Fatal(ref)
		}
	}
	for _, key := range []string{"TAG", "PORT", "DIR", "LABEL", "CMD"} {
		if !slices.ContainsFunc(r.References, func(v Reference) bool { return v.Key == key }) {
			t.Fatal(key)
		}
	}
	if !slices.ContainsFunc(r.Files, func(f File) bool { return f.Template && !f.Interpolation && !f.Service }) {
		t.Fatal(r.Files)
	}
	r = Analyze("testdata", Options{Profiles: []string{"debug"}, Reveal: true})
	if !r.Valid || r.Services["app"]["COPY"].Text != "secret-marker" || len(r.Services) != 3 {
		t.Fatal(r.Findings)
	}
}

func TestPrecedence(t *testing.T) {
	root := project(t, map[string]string{".env": "TAG=project", "first": "TAG=first", "next": "TAG=second\nCOPY=$TAG",
		"compose.yaml":  "services:\n  web:\n    environment: [X=$TAG, KEEP=y]\n    env_file: first\n",
		"override.yaml": "services:\n  web:\n    environment:\n      X: $TAG-override\n    env_file: next\n"})
	for _, tc := range []struct {
		files []string
		shell map[string]string
		want  string
	}{
		{nil, nil, "project"}, {[]string{"first"}, nil, "first"}, {[]string{"first", "next"}, nil, "second"},
		{[]string{"first", "next"}, map[string]string{"TAG": "shell"}, "shell"},
	} {
		r := Analyze(root, Options{ComposeFiles: []string{"compose.yaml", "override.yaml"}, EnvFiles: tc.files, Shell: tc.shell})
		m := r.Services["web"]
		if !r.Valid || r.Interpolation["TAG"].Text != tc.want || m["TAG"].Text != "second" || m["X"].Text != tc.want+"-override" || m["KEEP"].Text != "y" {
			t.Fatal(r)
		}
	}
}
func TestFiles(t *testing.T) {
	files := map[string]string{"custom": "X=1", "nested/.env": "BAD=2", "nested/.env.sample": "S=1"}
	for _, suffix := range []string{"example", "sample", "template", "local", "development", "production", "defaults"} {
		files[".env."+suffix] = "UNUSED=1"
	}
	r := Analyze(project(t, files), Options{Candidates: []string{"custom"}})
	if !r.Valid || len(r.Files) != len(files) || len(r.Interpolation) > 0 {
		t.Fatal(r)
	}
}
func TestEdits(t *testing.T) {
	text := "# head\r\nexport X = 'a\r\nb'  # note\r\nEMPTY=\r\nUNSET\r\nX2=\"a\\nb\"\r\n"
	d, issues := Parse(text, false)
	if len(issues) > 0 || d.Export(true) != text || d.Definitions()[1].Line != 4 || d.Definitions()[2].Set {
		t.Fatal(issues)
	}
	next, _, err := d.Propose(Edit{Op: "update", Key: "X", Value: "$A\nb"})
	if err != nil || next.Export(true) != strings.Replace(text, "'a\r\nb'", "\"$$A\\nb\"", 1) {
		t.Fatal(err, next.Export(true))
	}
	for _, x := range []Edit{{Op: "rename", Key: "X2", NewKey: "Y"}, {Op: "remove", Key: "UNSET"}, {Op: "add", Key: "Z", Value: "token"}} {
		next, _, err = next.Propose(x)
		if err != nil {
			t.Fatal(err)
		}
	}
	if strings.Contains(next.Export(false), "token") || !strings.Contains(next.Export(true), "Y=") || strings.Contains(next.Export(true), "UNSET") {
		t.Fatal("wrong edit")
	}
	if r := Analyze(project(t, map[string]string{".env": next.Export(true)}), Options{}); !r.Valid || r.Interpolation["X"].Text != "$A\nb" {
		t.Fatal(r)
	}
	dup, f := Parse("A=1\nA=2", false)
	if len(f) != 2 {
		t.Fatal(f)
	}
	if _, _, err = dup.Propose(Edit{Op: "remove", Key: "A"}); err == nil {
		t.Fatal("ambiguous edit")
	}
}

func TestNativeDotenv(t *testing.T) {
	for _, s := range []string{"A=unquoted # comment", "export A='a # b'", "A=\"a\\nb\"", "A='multi\nline'", "A=foo#bar", "A=bare", "A=", "A=$B", "A=${B:-other}", "A=$$B"} {
		native, err := dotenv.UnmarshalWithLookup(s, func(k string) (string, bool) { return "b", k == "B" })
		if err != nil {
			t.Fatal(err)
		}
		r := Analyze(project(t, map[string]string{".env": s}), Options{Shell: map[string]string{"B": "b"}})
		if !r.Valid || r.Interpolation["A"].Text != native["A"] {
			t.Error(s, r, native)
		}
	}
}
func TestGit(t *testing.T) {
	snapshot := func(text string) map[string]Document {
		d, _ := Parse(text, false)
		return map[string]Document{"app.env": d}
	}
	b := snapshot("X=$OLD\nY=a")
	l := snapshot("X=local-secret\nY=a")
	n := snapshot("X=$NEW\nZ=b")
	n["new"] = Document{}
	changes := Compare(b, l, n)
	for _, kind := range []string{"new-file", "changed-default", "added", "removed", "changed-references", "conflict", "local-override"} {
		if !slices.ContainsFunc(changes, func(c Change) bool { return c.Kind == kind }) {
			t.Fatal(changes)
		}
	}
	if strings.Contains(fmt.Sprint(changes), "local-secret") || !strings.Contains(l["app.env"].Export(true), "local-secret") {
		t.Fatal("unsafe diff")
	}
}

func TestUntrusted(t *testing.T) {
	for _, tc := range []struct{ yaml, code string }{
		{"include: [compose.yaml]", "include-cycle"}, {"include: [https://example.org/a]", "external-or-unsafe-path"},
		{"services: {x: {env_file: ../outside}}", "external-or-unsafe-path"},
		{"services: {x: {env_file: link}}", "unsafe-input"}, {"services: {x: {env_file: missing}}", "missing-file"},
		{"services: {x: {env_file: large}}", "limit"}, {"services: {x: {env_file: broken}}", "unterminated-quote"},
		{"services: [", "invalid-compose"}, {"services: {a: {}, a: {}}", "duplicate-or-unsupported-key"},
		{"services: {a: &a {x: *a}}", "limit"},
		{"services: {a: {image: '${M:?secret-marker}'}}", "required"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			root := project(t, map[string]string{"compose.yaml": tc.yaml, "large": strings.Repeat("A", MaxFile+1), "broken": "A='secret-marker"})
			if err := os.Symlink(filepath.Join(t.TempDir(), "outside"), filepath.Join(root, "link")); err != nil {
				t.Fatal(err)
			}
			r := Analyze(root, Options{})
			if r.Valid || !has(r, tc.code) || strings.Contains(fmt.Sprint(r), "secret-marker") {
				t.Fatal(r)
			}
		})
	}
}
func TestBudget(t *testing.T) {
	root := project(t, map[string]string{".env": "A=" + strings.Repeat("${X:-", 30) + "x" + strings.Repeat("}", 30)})
	if r := Analyze(root, Options{}); r.Valid || !has(r, "limit") {
		t.Fatal(r)
	}
	files := map[string]string{}
	for j := 0; j < MaxFiles+1; j++ {
		files[fmt.Sprint(j)+".env"] = ""
	}
	if r := Analyze(project(t, files), Options{}); r.Valid || !has(r, "limit") {
		t.Fatal("discovery limit")
	}
}
func BenchmarkAnalyze(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		if !Analyze("testdata", Options{}).Valid {
			b.Fatal("invalid")
		}
	}
}
func BenchmarkParse(b *testing.B) {
	var s strings.Builder
	for i := 0; i < 1000; i++ {
		fmt.Fprintf(&s, "KEY%d=value\n", i)
	}
	text := s.String()
	b.ReportAllocs()
	for b.Loop() {
		Parse(text, false)
	}
}

func TestProposals(t *testing.T) {
	root := project(t, map[string]string{"compose.yaml": "services: {web: {image: '${TAG:?required}'}}", ".env": "TAG=local"})
	d, _ := Parse("TAG=local", false)
	next, _, err := d.Propose(Edit{Op: "remove", Key: "TAG"})
	if err != nil {
		t.Fatal(err)
	}
	proposed := Analyze(root, Options{Proposed: map[string]Document{".env": next}})
	if proposed.Valid || !has(proposed, "required") {
		t.Fatal(proposed)
	}
	r := Analyze(root, Options{})
	if !r.Valid || r.Interpolation["TAG"].Text != "local" {
		t.Fatal(r)
	}
	if len(CompareReferences(Result{}, r)) != 1 {
		t.Fatal("missing usage diff")
	}
}
func TestTaintAndScope(t *testing.T) {
	t.Setenv("HOST_ONLY", "secret-marker")
	for _, s := range []string{"environment: ['$CUSTOM=foo']", "env_file: '$CUSTOM'"} {
		root := project(t, map[string]string{".env": "CUSTOM=leakMarker\nALIAS=$CUSTOM\nX=$HOST_ONLY\nA=$B\nB=$A", "compose.yaml": "services: {web: {" + s + "}}"})
		r := Analyze(root, Options{SecretKeys: map[string]bool{"CUSTOM": true}})
		if r.Valid || !has(r, "circular-reference") || !has(r, "unresolved") || strings.Contains(fmt.Sprint(r), "leakMarker") || strings.Contains(fmt.Sprint(r), "secret-marker") {
			t.Fatal("taint or lookup failed", r.Findings)
		}
	}
}
func TestInvalidDocuments(t *testing.T) {
	for _, s := range []string{"BAD KEY=1", "VAR=\"x\"bad", "A=\x00", "A='bad", strings.Repeat("k", MaxFile+1)} {
		if _, issues := Parse(s, false); len(issues) == 0 || issues[0].Severity != "error" {
			t.Fatal("accepted invalid file")
		}
	}
}
func ExampleAnalyze() {
	r := Analyze("testdata", Options{Shell: map[string]string{"TAG": "stable"}})
	if r.Valid {
		fmt.Println(r.Services["app"]["X"].Text, r.Services["app"]["COPY"].Text)
	}
	// Output: stable [redacted]
}

func TestAnchorsAndOverrides(t *testing.T) {
	root := project(t, map[string]string{
		"compose.yaml":          "x-base: &base\n  KEEP: $TAG\n  LOCAL: base\nservices:\n  app:\n    env_file: app.env\n    environment:\n      <<: *base\n      LOCAL: local\n",
		"app.env":               "READ=$LOCAL\nSECOND=$KEEP",
		"compose.override.yaml": "services: {app: {environment: {KEEP: override}}}",
	})
	r := Analyze(root, Options{Shell: map[string]string{"TAG": "original"}})
	if !r.Valid || r.Services["app"]["READ"].Text != "local" || r.Services["app"]["SECOND"].Text != "override" {
		t.Fatal(r)
	}
}
func FuzzDocument(f *testing.F) {
	for _, s := range []string{"A=1", "A='x\ny'", "export BAD#", "A=$$\r\n", "X=\x00"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		d, findings := Parse(s, false)
		if len(findings) == 0 && d.Export(true) != s {
			t.Fatal("round trip failed")
		}
	})
}

func TestExpansionLimit(t *testing.T) {
	s := "A=x\n"
	for i := 0; i < 23; i++ {
		s += "A=$A$A\n"
	}
	r := Analyze(project(t, map[string]string{".env": s}), Options{})
	if r.Valid || !has(r, "limit") {
		t.Fatal("expansion not bounded")
	}
}
func TestSecretPattern(t *testing.T) {
	r := Analyze(project(t, map[string]string{".env": "SPECIAL=hide-this\nCOPY=$SPECIAL"}), Options{SecretPatterns: []string{"special"}})
	if !r.Valid || strings.Contains(fmt.Sprint(r), "hide-this") {
		t.Fatal("pattern not enforced")
	}
}
