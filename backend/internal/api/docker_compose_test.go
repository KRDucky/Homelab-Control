// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"net/http"
	"strings"
	"testing"

	"homelab-control/backend/internal/auth"
	"homelab-control/backend/internal/broker/proto"
	"homelab-control/backend/internal/composeinfo"
)

// Labelled fixtures, not captured from a host.

const (
	projBase  = "/api/v1/docker/endpoints/system/projects/web"
	projToken = "hcp1.abc.AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	envSecret = "env-secret-value-77"
)

func composeFake() *fakeBroker {
	fb := dockerFake()
	proj := &composeinfo.Project{Endpoint: "system", Name: "web", Owner: "homecontrol", Writable: true}
	fb.results["docker.project.source"] = composeinfo.SourceView{Project: proj, Source: &composeinfo.Source{Files: []composeinfo.FileContent{}, Env: composeinfo.EnvView{Path: ".env", Entries: []composeinfo.EnvEntry{}}}}
	fb.results["docker.project.reveal"] = composeinfo.RevealView{Key: "DB_PASSWORD", Value: envSecret}
	for _, k := range []string{"lifecycle", "destroy", "adopt", "edit"} {
		fb.results["docker.project."+k+".plan"] = composeinfo.PlanView{Project: proj, Risk: "reversible", Token: projToken}
		fb.results["docker.project."+k+".apply"] = composeinfo.ApplyView{OperationID: "op-1", Outcome: "succeeded", Message: "ok"}
	}
	return fb
}

var composeScopes = []string{auth.ScopeDockerRead, auth.ScopeDockerOperate, auth.ScopeDockerConfigure, auth.ScopeDockerDestroy}

func TestComposeRoutesScopes(t *testing.T) {
	cases := []struct{ path, body, scope string }{
		{projBase + "/lifecycle/plan", `{"action":"up"}`, "docker.operate"},
		{projBase + "/lifecycle/apply", `{"action":"up","token":"` + projToken + `"}`, "docker.operate"},
		{projBase + "/destroy/plan", `{}`, "docker.destroy"},
		{projBase + "/destroy/apply", `{"token":"` + projToken + `","confirm":"web"}`, "docker.destroy"},
		{projBase + "/adopt/plan", `{}`, "docker.configure"},
		{projBase + "/edit/plan", `{"file":"compose.yaml","base":"` + strings.Repeat("a", 64) + `","content":"services: {}\n"}`, "docker.configure"},
		{projBase + "/env/reveal", `{"key":"DB_PASSWORD"}`, "docker.configure"},
	}
	// docker.read alone grants none of the write routes; docker.operate does not grant destroy.
	h := harnessWith(t, composeFake(), []string{auth.ScopeDockerRead, auth.ScopeDockerOperate})
	for _, c := range cases {
		if c.scope == "docker.operate" {
			continue
		}
		if rr := h.post(c.path, c.body); rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), c.scope) {
			t.Errorf("%s without %s: %d %s", c.path, c.scope, rr.Code, rr.Body)
		}
	}
	h = harnessWith(t, composeFake(), []string{auth.ScopeDockerRead})
	if rr := h.post(cases[0].path, cases[0].body); rr.Code != http.StatusForbidden {
		t.Errorf("lifecycle with docker.read: %d", rr.Code)
	}
	if rr := h.do("GET", projBase+"/source", "", packagesHeaders(h)); rr.Code != http.StatusForbidden {
		t.Errorf("source with docker.read: %d", rr.Code)
	}
	// No CSRF token.
	h = harnessWith(t, composeFake(), composeScopes)
	if rr := h.do("POST", cases[0].path, cases[0].body, map[string]string{"Origin": testOrigin, "Content-Type": "application/json"}); rr.Code != http.StatusForbidden {
		t.Errorf("no CSRF: %d", rr.Code)
	}
	for _, c := range cases {
		if rr := h.post(c.path, c.body); rr.Code != http.StatusOK {
			t.Errorf("%s with scope: %d %s", c.path, rr.Code, rr.Body)
		}
	}
	// The new scopes are not default grants.
	for _, s := range strings.Split(auth.DefaultScopes, ",") {
		if strings.HasPrefix(s, "docker.") && s != auth.ScopeDockerRead {
			t.Errorf("default scope %s", s)
		}
	}
}

func TestComposeRouteValidation(t *testing.T) {
	h := harnessWith(t, composeFake(), composeScopes)
	for name, c := range map[string]struct{ path, body string }{
		"bad project":           {"/api/v1/docker/endpoints/system/projects/Web/lifecycle/plan", `{"action":"up"}`},
		"down -v":               {projBase + "/lifecycle/plan", `{"action":"down-volumes"}`},
		"volumes field":         {projBase + "/lifecycle/plan", `{"action":"down","volumes":true}`},
		"review with token":     {projBase + "/lifecycle/plan", `{"action":"up","token":"` + projToken + `"}`},
		"apply without token":   {projBase + "/lifecycle/apply", `{"action":"up"}`},
		"destroy no confirm":    {projBase + "/destroy/apply", `{"token":"` + projToken + `"}`},
		"destroy with action":   {projBase + "/destroy/plan", `{"action":"down"}`},
		"edit env content":      {projBase + "/edit/plan", `{"file":".env","base":"","content":"A=1"}`},
		"edit traversal":        {projBase + "/edit/plan", `{"file":"../x.yaml","base":"` + strings.Repeat("a", 64) + `","content":"x"}`},
		"reveal with extra":     {projBase + "/env/reveal", `{"key":"A","token":"x"}`},
		"reveal bad key":        {projBase + "/env/reveal", `{"key":"A B"}`},
		"recreate no service":   {projBase + "/lifecycle/plan", `{"action":"recreate"}`},
		"service flag":          {projBase + "/lifecycle/plan", `{"action":"recreate","service":"--all"}`},
		"edit apply wrong file": {projBase + "/edit/apply", `{"file":"/etc/passwd","base":"` + strings.Repeat("a", 64) + `","content":"x","token":"` + projToken + `"}`},
	} {
		if rr := h.post(c.path, c.body); rr.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, rr.Code, rr.Body)
		}
	}
	// A compose file larger than 64 KiB is refused before the broker.
	big := `{"file":"compose.yaml","base":"` + strings.Repeat("a", 64) + `","content":"` + strings.Repeat("x", composeinfo.MaxComposeBytes+1) + `"}`
	if rr := h.post(projBase+"/edit/plan", big); rr.Code != http.StatusBadRequest && rr.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized content: %d", rr.Code)
	}
	// A 64 KiB file escaped as JSON fits the edit body cap and the broker frame.
	escaped := `{"file":"compose.yaml","base":"` + strings.Repeat("a", 64) + `","content":"` + strings.Repeat(`\"`, composeinfo.MaxComposeBytes/2) + `"}`
	if rr := h.post(projBase+"/edit/plan", escaped); rr.Code != http.StatusOK {
		t.Errorf("64 KiB escaped content: %d %s", rr.Code, rr.Body)
	}
}

func TestComposeAuditCarriesNoSecrets(t *testing.T) {
	fb := composeFake()
	h := harnessWith(t, fb, composeScopes)
	if code := h.stepUp(fullPW); code != http.StatusOK {
		t.Fatalf("step-up %d", code)
	}
	rr := h.post(projBase+"/env/reveal", `{"key":"DB_PASSWORD"}`)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), envSecret) {
		t.Fatalf("reveal %d %s", rr.Code, rr.Body)
	}
	if last := fb.actors[len(fb.actors)-1]; last.StepUpAt == 0 {
		t.Fatal("step-up time not forwarded to the broker for reveal")
	}
	body := `{"file":".env","base":"` + strings.Repeat("b", 64) + `","set":{"API_KEY":"` + envSecret + `"},"unset":["OLD"],"token":"` + projToken + `"}`
	if rr := h.post(projBase+"/edit/apply", body); rr.Code != http.StatusOK {
		t.Fatalf("edit apply %d %s", rr.Code, rr.Body)
	}
	if rr := h.post(projBase+"/edit/plan", `{"file":"compose.yaml","base":"`+strings.Repeat("a", 64)+`","content":"password: `+envSecret+`\n"}`); rr.Code != http.StatusOK {
		t.Fatalf("edit plan %d", rr.Code)
	}
	a := h.audit.String()
	if strings.Contains(a, envSecret) || strings.Contains(a, projToken) || strings.Contains(a, "hcp1.") {
		t.Fatalf("audit carries a value, content or token: %s", a)
	}
	for _, want := range []string{"docker.project.reveal", "key=DB_PASSWORD", "docker.project.edit.apply", "file=.env keys=API_KEY,OLD"} {
		if !strings.Contains(a, want) {
			t.Fatalf("audit lacks %q: %s", want, a)
		}
	}
	// The broker refusing a step-up is passed on.
	fb.errs["docker.project.lifecycle.apply"] = &proto.Error{Code: proto.CodeStepUpRequired, Message: "re-enter your password"}
	if rr := h.post(projBase+"/lifecycle/apply", `{"action":"down","token":"`+projToken+`"}`); rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), "step_up_required") {
		t.Fatalf("step-up refusal: %d %s", rr.Code, rr.Body)
	}
}
