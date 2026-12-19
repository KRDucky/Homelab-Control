// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package composeinfo

import (
	"errors"
	"strings"
	"testing"
)

func str(s string) *string { return &s }

const envFixture = `# database (labelled fixture)
export DB_PASSWORD=hunter2-secret
API_KEY='a b#c'
QUOTED="line\"one"
EMPTY=
TZ=Europe/Berlin # inline comment
MULTI="first
second"
not a variable line
`

func TestParseEnvMasksAndLooksUp(t *testing.T) {
	d := ParseEnv(envFixture)
	view := d.View()
	for _, e := range view {
		if e.Kind == "var" && e.Key == "" {
			t.Fatalf("var without key: %+v", e)
		}
	}
	keys := []string{}
	for _, e := range view {
		if e.Kind == "var" {
			keys = append(keys, e.Key)
		}
	}
	if strings.Join(keys, ",") != "DB_PASSWORD,API_KEY,QUOTED,EMPTY,TZ,MULTI" {
		t.Fatalf("keys %v", keys)
	}
	for k, want := range map[string]string{"DB_PASSWORD": "hunter2-secret", "API_KEY": "a b#c", "QUOTED": `line"one`, "EMPTY": "", "TZ": "Europe/Berlin", "MULTI": "first\nsecond"} {
		if got, ok := d.Lookup(k); !ok || got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	// No value ever appears in the view.
	for _, e := range view {
		s := e.Key + e.Kind
		for _, secret := range []string{"hunter2", "a b#c", "Berlin", "first"} {
			if strings.Contains(s, secret) {
				t.Fatalf("value leaked into view: %+v", e)
			}
		}
	}
	red := Redact("error: password hunter2-secret rejected for first and Europe/Berlin", d.Secrets())
	if strings.Contains(red, "hunter2") || strings.Contains(red, "Europe/Berlin") || strings.Contains(red, "first") {
		t.Fatalf("not redacted: %s", red)
	}
}

func TestEnvApplyKeepsOtherLines(t *testing.T) {
	d := ParseEnv(envFixture)
	out, changes, err := d.Apply(map[string]string{"DB_PASSWORD": "new pass", "NEW_KEY": "v1"}, []string{"EMPTY"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "export DB_PASSWORD='new pass'\n") || !strings.Contains(out, "NEW_KEY=v1\n") || strings.Contains(out, "EMPTY=") {
		t.Fatalf("apply output:\n%s", out)
	}
	for _, keep := range []string{"# database (labelled fixture)", "API_KEY='a b#c'", "TZ=Europe/Berlin # inline comment", "MULTI=\"first\nsecond\"", "not a variable line"} {
		if !strings.Contains(out, keep) {
			t.Fatalf("lost line %q:\n%s", keep, out)
		}
	}
	if len(changes) != 3 || changes[0] != (EnvChange{"DB_PASSWORD", "changed"}) || changes[1] != (EnvChange{"EMPTY", "removed"}) || changes[2] != (EnvChange{"NEW_KEY", "added"}) {
		t.Fatalf("changes %+v", changes)
	}
	// Round trip: the written value reads back unchanged.
	if v, _ := ParseEnv(out).Lookup("DB_PASSWORD"); v != "new pass" {
		t.Fatalf("round trip %q", v)
	}
	if _, _, err := d.Apply(map[string]string{"MULTI": "x"}, nil); err == nil {
		t.Fatal("multi-line value edited")
	}
	if _, _, err := d.Apply(nil, []string{"MISSING"}); err == nil {
		t.Fatal("unset of a missing key accepted")
	}
	if _, _, err := d.Apply(map[string]string{"TZ": "Europe/Berlin"}, nil); !errors.Is(err, ErrNoChange) {
		t.Fatalf("no-op change: %v", err)
	}
	dup := ParseEnv("A=1\nA=2\n")
	if _, _, err := dup.Apply(map[string]string{"A": "3"}, nil); err == nil {
		t.Fatal("duplicate key edited")
	}
	noNL := ParseEnv("A=1")
	if out, _, _ := noNL.Apply(map[string]string{"A": "2"}, nil); out != "A=2" {
		t.Fatalf("missing trailing newline not kept: %q", out)
	}
}

func TestValidateRequests(t *testing.T) {
	base := Request{Version: 1, Endpoint: "system", Project: "media"}
	ok := []Request{
		{Kind: KindSource, Mode: ModeRead},
		{Kind: KindReveal, Mode: ModeRead, Key: "DB_PASSWORD"},
		{Kind: KindLifecycle, Mode: ModeReview, Action: ActionUp},
		{Kind: KindLifecycle, Mode: ModeReview, Action: ActionRecreate, Service: "web"},
		{Kind: KindDestroy, Mode: ModeReview, Action: ActionDownVolumes},
		{Kind: KindDestroy, Mode: ModeApply, Action: ActionDownVolumes, Digest: strings.Repeat("a", 64), Confirm: "media"},
		{Kind: KindAdopt, Mode: ModeReview, Action: ActionAdopt},
		{Kind: KindEdit, Mode: ModeReview, Action: ActionEdit, Edit: &Edit{File: "compose.yaml", Base: strings.Repeat("b", 64), Content: str("services: {}\n")}},
		{Kind: KindEdit, Mode: ModeReview, Action: ActionEdit, Edit: &Edit{File: ".env", Set: map[string]string{"A": "1"}}},
	}
	for _, r := range ok {
		r.Version, r.Endpoint, r.Project = base.Version, base.Endpoint, base.Project
		if err := r.Validate(); err != nil {
			t.Errorf("%+v: %v", r, err)
		}
	}
	bad := map[string]Request{
		"down -v as lifecycle":     {Kind: KindLifecycle, Mode: ModeReview, Action: "down -v"},
		"volumes action":           {Kind: KindLifecycle, Mode: ModeReview, Action: ActionDownVolumes},
		"recreate without service": {Kind: KindLifecycle, Mode: ModeReview, Action: ActionRecreate},
		"up with service":          {Kind: KindLifecycle, Mode: ModeReview, Action: ActionUp, Service: "web"},
		"apply without digest":     {Kind: KindLifecycle, Mode: ModeApply, Action: ActionUp},
		"confirm on lifecycle":     {Kind: KindLifecycle, Mode: ModeReview, Action: ActionDown, Confirm: "media"},
		"service flag injection":   {Kind: KindLifecycle, Mode: ModeReview, Action: ActionRecreate, Service: "--volumes"},
		"path traversal":           {Kind: KindEdit, Mode: ModeReview, Action: ActionEdit, Edit: &Edit{File: "../etc/passwd", Base: strings.Repeat("b", 64), Content: str("x")}},
		"absolute file":            {Kind: KindEdit, Mode: ModeReview, Action: ActionEdit, Edit: &Edit{File: "/etc/passwd", Base: strings.Repeat("b", 64), Content: str("x")}},
		"env as text":              {Kind: KindEdit, Mode: ModeReview, Action: ActionEdit, Edit: &Edit{File: ".env", Content: str("A=1")}},
		"env newline value":        {Kind: KindEdit, Mode: ModeReview, Action: ActionEdit, Edit: &Edit{File: ".env", Set: map[string]string{"A": "1\nB=2"}}},
		"env bad key":              {Kind: KindEdit, Mode: ModeReview, Action: ActionEdit, Edit: &Edit{File: ".env", Set: map[string]string{"A-B": "1"}}},
		"compose without base":     {Kind: KindEdit, Mode: ModeReview, Action: ActionEdit, Edit: &Edit{File: "compose.yaml", Content: str("x")}},
		"compose too large":        {Kind: KindEdit, Mode: ModeReview, Action: ActionEdit, Edit: &Edit{File: "compose.yaml", Base: strings.Repeat("b", 64), Content: str(strings.Repeat("x", MaxComposeBytes+1))}},
		"reveal bad key":           {Kind: KindReveal, Mode: ModeRead, Key: "$(id)"},
	}
	for name, r := range bad {
		r.Version, r.Endpoint, r.Project = base.Version, base.Endpoint, base.Project
		if err := r.Validate(); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if err := (Request{Version: 1, Kind: KindSource, Mode: ModeRead, Endpoint: "system", Project: "Bad Name"}).Validate(); err == nil {
		t.Error("bad project name accepted")
	}
}

func TestUnifiedDiff(t *testing.T) {
	old := "services:\n  web:\n    image: nginx:1.27\n    restart: unless-stopped\n"
	nw := "services:\n  web:\n    image: nginx:1.28\n    restart: unless-stopped\n"
	d, trunc := UnifiedDiff("compose.yaml", old, nw)
	if trunc || !strings.Contains(d, "-    image: nginx:1.27\n+    image: nginx:1.28\n") || !strings.HasPrefix(d, "--- a/compose.yaml\n+++ b/compose.yaml\n@@ -1,4 +1,4 @@") {
		t.Fatalf("diff:\n%s", d)
	}
	if d, _ := UnifiedDiff("x", "a\n", "a\n"); d != "" {
		t.Fatal("diff of equal texts")
	}
	big := strings.Repeat("line\n", 5000)
	if _, trunc := UnifiedDiff("x", big, "other\n"+big+"x\n"); !trunc {
		t.Fatal("large diff not truncated")
	}
}

func TestAdoptionStoreAndCompare(t *testing.T) {
	h := strings.Repeat("a", 64)
	b := []byte(`{"version":1,"projects":[{"endpoint":"system","project":"media","workingDir":"/opt/dockhand/media","ownerAtAdoption":"dockhand","files":[{"path":"compose.yaml","sha256":"` + h + `"},{"path":".env","sha256":""}],"adoptedAt":"2026-12-18T00:00:00Z","adoptedBy":"admin"}]}`)
	s, err := ParseStore(b)
	if err != nil {
		t.Fatal(err)
	}
	rec, ok := s.Find("system", "media")
	if !ok {
		t.Fatal("record missing")
	}
	now := []FileInfo{{Path: "compose.yaml", SHA256: h, Exists: true}, {Path: ".env"}}
	if c := rec.Compare(now); len(c) != 0 {
		t.Fatalf("unchanged reported %v", c)
	}
	now[1] = FileInfo{Path: ".env", SHA256: strings.Repeat("c", 64), Exists: true}
	if c := rec.Compare(now); len(c) != 1 || c[0] != ".env" {
		t.Fatalf("changed %v", c)
	}
	if c := rec.Compare(now[:1]); len(c) != 1 || c[0] != ".env" {
		t.Fatalf("missing file %v", c)
	}
	for _, bad := range []string{
		`{"version":2,"projects":[]}`,
		`{"version":1,"projects":[{"endpoint":"system","project":"m","workingDir":"rel","files":[{"path":"c.yaml","sha256":""}]}]}`,
		`{"version":1,"projects":[{"endpoint":"system","project":"m","workingDir":"/x","files":[{"path":"../c.yaml","sha256":""}]}]}`,
		`{"version":1,"projects":[],"extra":1}`,
	} {
		if _, err := ParseStore([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	s.Put(AdoptionRecord{Endpoint: "alice", Project: "app", WorkingDir: "/home/alice/app", Files: []AdoptedFile{{Path: "compose.yaml"}}})
	if len(s.Projects) != 2 || s.Projects[0].Endpoint != "alice" {
		t.Fatalf("put %+v", s.Projects)
	}
}

func TestRiskClasses(t *testing.T) {
	for action, want := range map[string]string{ActionUp: RiskReversible, ActionStart: RiskReversible, ActionPull: RiskReversible,
		ActionDown: RiskDisruptive, ActionStop: RiskDisruptive, ActionRestart: RiskDisruptive, ActionRecreate: RiskDisruptive} {
		if got := Risk(KindLifecycle, action); got != want {
			t.Errorf("%s: %s", action, got)
		}
	}
	if Risk(KindDestroy, ActionDownVolumes) != RiskDestructive || Risk(KindEdit, ActionEdit) != RiskReversible || Risk(KindAdopt, ActionAdopt) != RiskReversible {
		t.Error("kind risks")
	}
}

func TestRequestRequiresEOF(t *testing.T) {
	const req = `{"version":1,"kind":"source","mode":"read","endpoint":"system","project":"media"}`
	if _, err := UnmarshalRequest([]byte(req + "\n")); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"{}", "]", "}", "null", "!"} {
		if _, err := UnmarshalRequest([]byte(req + suffix)); err == nil {
			t.Fatalf("accepted suffix %q", suffix)
		}
	}
}
