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
	"homelab-control/backend/internal/dockerinstall"
)

// Labelled fixtures (not captured from a host).
func dockerInstallFake() *fakeBroker {
	fb := dockerFake()
	info := fb.results["broker.info"].(map[string]any)
	for _, op := range []string{"docker.install.status", "docker.install.source.plan", "docker.install.source.apply", "docker.install.packages.plan", "docker.install.packages.apply"} {
		info["ops"] = append(info["ops"].([]map[string]string), map[string]string{"name": op})
	}
	fb.results["docker.install.status"] = dockerinstall.Status{Next: dockerinstall.NextSourceDocker, Engine: "none", Compose: "none", Source: dockerinstall.SourceReport{State: dockerinstall.SourceAbsent}}
	fb.results["docker.install.source.plan"] = dockerinstall.SourcePlan{Source: "docker", Token: testToken, Risk: "disruptive", StepUpRequired: true}
	fb.results["docker.install.packages.plan"] = dockerinstall.PackagesPlan{Source: "docker", Token: testToken, Targets: []string{"docker-ce=5:29.1.3-1~debian.13~trixie"}}
	fb.results["docker.install.source.apply"] = dockerinstall.Outcome{Action: "docker", Outcome: "succeeded"}
	fb.results["docker.install.packages.apply"] = dockerinstall.Outcome{Action: "docker", Outcome: "succeeded"}
	return fb
}

func TestDockerInstallScopes(t *testing.T) {
	plan := `{"source":"docker"}`
	// docker.read sees the status but cannot plan or apply.
	r := harnessWith(t, dockerInstallFake(), []string{auth.ScopeDockerRead})
	if rr := r.do("GET", "/api/v1/docker/install", "", packagesHeaders(r)); rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "source-docker") {
		t.Fatalf("status: %d %s", rr.Code, rr.Body)
	}
	for _, p := range []string{"source/plan", "source/apply", "packages/plan", "packages/apply"} {
		if rr := r.do("POST", "/api/v1/docker/install/"+p, plan, jsonHeaders(r)); rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), "docker.install") {
			t.Fatalf("%s with docker.read: %d %s", p, rr.Code, rr.Body)
		}
	}
	// docker.install does not imply docker.read, and needs CSRF.
	w := harnessWith(t, dockerInstallFake(), []string{auth.ScopeDockerInstall})
	if rr := w.do("GET", "/api/v1/docker/install", "", packagesHeaders(w)); rr.Code != http.StatusForbidden {
		t.Fatalf("status with docker.install only: %d", rr.Code)
	}
	if rr := w.do("POST", "/api/v1/docker/install/source/plan", plan, map[string]string{"Origin": testOrigin, "Content-Type": "application/json"}); rr.Code != http.StatusForbidden {
		t.Fatalf("missing CSRF: %d", rr.Code)
	}
	if rr := w.do("POST", "/api/v1/docker/install/source/plan", plan, jsonHeaders(w)); rr.Code != http.StatusOK {
		t.Fatalf("plan: %d %s", rr.Code, rr.Body)
	}
	for _, s := range strings.Split(auth.DefaultScopes, ",") {
		if strings.TrimSpace(s) == auth.ScopeDockerInstall {
			t.Fatal("docker.install must not be a default scope")
		}
	}
}

func TestDockerInstallBodies(t *testing.T) {
	fb := dockerInstallFake()
	h := harnessWith(t, fb, []string{auth.ScopeDockerInstall})
	bad := map[string]string{
		"source/plan":      `{"source":"ppa"}`,
		"source/plan ":     `{"source":"docker","token":"` + testToken + `"}`,
		"packages/plan":    `{"source":"docker","uri":"https://evil.example"}`,
		"source/apply":     `{"source":"docker"}`,
		"source/apply ":    `{"source":"docker","token":"` + testToken + `","targets":["docker-ce=1"]}`,
		"packages/apply":   `{"source":"docker","token":"` + testToken + `"}`,
		"packages/apply ":  `{"source":"docker","token":"` + testToken + `","targets":["nginx=1"]}`,
		"packages/apply  ": `{"source":"docker","token":"` + testToken + `","targets":["docker-ce=1 --allow-unauthenticated"]}`,
	}
	n := len(fb.ops)
	for p, body := range bad {
		if rr := h.do("POST", "/api/v1/docker/install/"+strings.TrimSpace(p), body, jsonHeaders(h)); rr.Code != http.StatusBadRequest {
			t.Errorf("%s %s: %d %s", p, body, rr.Code, rr.Body)
		}
	}
	if len(fb.ops) != n {
		t.Fatalf("broker called for bad bodies: %v", fb.ops[n:])
	}
	// The broker's refusals map to HTTP: missing step-up and a typed-confirmation error.
	fb.errs["docker.install.packages.apply"] = &proto.Error{Code: proto.CodeStepUpRequired, Message: "re-enter your password"}
	body := `{"source":"docker","token":"` + testToken + `","targets":["docker-ce=5:29.1.3-1~debian.13~trixie"],"confirm":"switch to docker-ce"}`
	if rr := h.do("POST", "/api/v1/docker/install/packages/apply", body, jsonHeaders(h)); rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), "step_up_required") {
		t.Fatalf("step-up: %d %s", rr.Code, rr.Body)
	}
	delete(fb.errs, "docker.install.packages.apply")
	if rr := h.do("POST", "/api/v1/docker/install/packages/apply", body, jsonHeaders(h)); rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "succeeded") {
		t.Fatalf("apply: %d %s", rr.Code, rr.Body)
	}
	a := h.audit.String()
	if !strings.Contains(a, "docker.install.packages.apply") || strings.Contains(a, testToken) {
		t.Fatalf("audit: %s", a)
	}
}
