// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package dockerinfo

import (
	"strings"
	"testing"
)

func TestUnmarshalRequest(t *testing.T) {
	good := []string{`{"version":1,"op":"endpoints"}`, `{"version":1,"op":"detect"}`, `{"version":1,"op":"inventory","endpoint":"system"}`}
	for _, g := range good {
		if _, err := UnmarshalRequest([]byte(g)); err != nil {
			t.Fatalf("%s: %v", g, err)
		}
	}
	bad := []string{`{"version":2,"op":"endpoints"}`, `{"version":1,"op":"create"}`, `{"version":1,"op":"inventory"}`,
		`{"version":1,"op":"inventory","endpoint":"/var/run/docker.sock"}`, `{"version":1,"op":"endpoints","endpoint":"system"}`,
		`{"version":1,"op":"endpoints","socket":"/x"}`}
	for _, b := range bad {
		if _, err := UnmarshalRequest([]byte(b)); err == nil {
			t.Fatalf("accepted %s", b)
		}
	}
}

func TestParseConfig(t *testing.T) {
	ok := `{"version":1,"endpoints":[{"id":"system","label":"System","mode":"rootful","socket":"/var/run/docker.sock"},{"id":"alice","label":"Alice","mode":"rootless","uid":1000,"socket":"/run/user/1000/docker.sock"}],"stacksRoot":"/srv/stacks","managers":[{"kind":"arcane","root":"/opt/arcane"}]}`
	c, err := ParseConfig([]byte(ok))
	if err != nil || len(c.Endpoints) != 2 || c.StacksRoot != "/srv/stacks" {
		t.Fatalf("%v %+v", err, c)
	}
	bad := map[string]string{
		"version":        `{"version":2,"endpoints":[{"id":"a","label":"A","mode":"rootful","socket":"/s"}]}`,
		"none":           `{"version":1,"endpoints":[]}`,
		"dup":            `{"version":1,"endpoints":[{"id":"a","label":"A","mode":"rootful","socket":"/s"},{"id":"a","label":"B","mode":"rootful","socket":"/t"}]}`,
		"rootless uid 0": `{"version":1,"endpoints":[{"id":"a","label":"A","mode":"rootless","socket":"/s"}]}`,
		"rootful uid":    `{"version":1,"endpoints":[{"id":"a","label":"A","mode":"rootful","uid":5,"socket":"/s"}]}`,
		"dirty socket":   `{"version":1,"endpoints":[{"id":"a","label":"A","mode":"rootful","socket":"/run/../s"}]}`,
		"unknown field":  `{"version":1,"endpoints":[{"id":"a","label":"A","mode":"rootful","socket":"/s","tcp":"x"}]}`,
		"manager":        `{"version":1,"endpoints":[{"id":"a","label":"A","mode":"rootful","socket":"/s"}],"managers":[{"kind":"portainer","root":"/x"}]}`,
		"stacks root /":  `{"version":1,"endpoints":[{"id":"a","label":"A","mode":"rootful","socket":"/s"}],"stacksRoot":"/"}`,
		"trailing":       `{"version":1,"endpoints":[{"id":"a","label":"A","mode":"rootful","socket":"/s"}]} {}`,
	}
	for name, b := range bad {
		if _, err := ParseConfig([]byte(b)); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
}

func TestWithinAndClassify(t *testing.T) {
	if Within("/srv/stacks2/x", "/srv/stacks") || !Within("/srv/stacks/x", "/srv/stacks") || !Within("/srv/stacks", "/srv/stacks") || Within("relative", "/srv") {
		t.Fatal("Within boundary")
	}
	c := Config{StacksRoot: "/srv/stacks", Managers: []ManagerConfig{{Kind: OwnerKomodo, Root: "/srv/stacks/komodo"}}}
	yes := func(string) bool { return true }
	no := func(string) bool { return false }
	cases := []struct {
		wd, want   string
		marker, gt bool
	}{
		{"/srv/stacks/media", OwnerHomeControl, true, true},
		{"/srv/stacks/komodo/app", OwnerKomodo, false, true},
		{"/srv/stacks/plain", OwnerGit, false, true},
		{"/srv/stacks/plain", OwnerUnknown, false, false},
		{"/elsewhere", OwnerUnknown, true, false},
		{"", OwnerUnknown, true, true},
	}
	for _, cs := range cases {
		f := Facts{HasMarker: no, HasGit: no}
		if cs.marker {
			f.HasMarker = yes
		}
		if cs.gt {
			f.HasGit = yes
		}
		got, ev := Classify(cs.wd, c, f)
		if got != cs.want || len(ev) == 0 {
			t.Fatalf("%s: %s %v", cs.wd, got, ev)
		}
	}
	// A marker outside stacksRoot is not HomeControl evidence.
	if got, _ := Classify("/elsewhere", Config{}, Facts{HasMarker: yes}); got != OwnerUnknown {
		t.Fatal(got)
	}
}

func TestValidateRejects(t *testing.T) {
	ep := EndpointStatus{ID: "system", Label: "System", Mode: ModeRootful}
	if ValidateInventory(Inventory{Endpoint: ep, Projects: []Project{{Name: "p", Owner: "portainer", AdoptionRequired: true}}}) == nil {
		t.Fatal("unknown owner accepted")
	}
	if ValidateInventory(Inventory{Endpoint: ep, Projects: []Project{{Name: "p", Owner: OwnerHomeControl, AdoptionRequired: true}}}) == nil {
		t.Fatal("adoption mismatch accepted")
	}
	if ValidateInventory(Inventory{Endpoint: ep, Containers: []Container{{ID: "x", Name: "c", State: "running"}}}) == nil {
		t.Fatal("bad container id accepted")
	}
	if ValidateInventory(Inventory{Endpoint: ep, Containers: []Container{{ID: strings.Repeat("a", 64), Name: "c", State: "zombie"}}}) == nil {
		t.Fatal("unknown state accepted")
	}
	if ValidateEndpoints(EndpointList{ConfigSource: "file", Endpoints: []EndpointStatus{ep, ep}}) == nil {
		t.Fatal("duplicate endpoints accepted")
	}
	if ValidateDetect(Detect{HostTimezone: "../../etc/passwd"}) == nil {
		t.Fatal("bad timezone accepted")
	}
	if ProxyLike("bridge") || !ProxyLike("Traefik_public") {
		t.Fatal("ProxyLike")
	}
}

func TestTopValue(t *testing.T) {
	v, n, total, ok := TopValue(map[string]int{"1000": 3, "99": 3, "0": 1})
	if !ok || v != "1000" || n != 3 || total != 7 {
		t.Fatal(v, n, total)
	}
	if _, _, _, ok := TopValue(nil); ok {
		t.Fatal("empty")
	}
}
