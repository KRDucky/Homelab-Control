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
	"homelab-control/backend/internal/dockerinfo"
	"homelab-control/backend/internal/modules"
)

var dockerScopes = []string{auth.ScopeDockerRead}

var dockerPaths = []string{"/api/v1/docker/endpoints", "/api/v1/docker/endpoints/system/inventory", "/api/v1/docker/onboarding/detect"}

// Labelled fixtures (not captured from a host).
func dockerFake() *fakeBroker {
	fb := newFake()
	info := fb.results["broker.info"].(map[string]any)
	info["ops"] = append(info["ops"].([]map[string]string), map[string]string{"name": "docker.endpoints.list"}, map[string]string{"name": "docker.inventory"}, map[string]string{"name": "docker.onboarding.detect"})
	ep := dockerinfo.EndpointStatus{ID: "system", Label: "System Docker", Mode: dockerinfo.ModeRootful, Reachable: true, Engine: &dockerinfo.EngineInfo{Version: "28.2.2", APIVersion: "1.50", OS: "linux", Arch: "amd64"}}
	fb.results["docker.endpoints.list"] = dockerinfo.EndpointList{Helper: dockerinfo.HelperAvailable, ConfigSource: "default", Endpoints: []dockerinfo.EndpointStatus{ep}}
	fb.results["docker.inventory"] = dockerinfo.InventoryView{Helper: dockerinfo.HelperAvailable, Inventory: &dockerinfo.Inventory{
		Endpoint:   ep,
		Projects:   []dockerinfo.Project{{Name: "media", Owner: dockerinfo.OwnerDockhand, Evidence: []string{"under dockhand root"}, WorkingDir: "/srv/secret-stacks/media", ConfigFiles: []string{}, Services: []string{"sonarr"}, Containers: 1, Running: 1, AdoptionRequired: true}},
		Containers: []dockerinfo.Container{{ID: strings.Repeat("a", 64), Name: "sonarr", Image: "lscr.io/linuxserver/sonarr:4", State: "running", Ports: []dockerinfo.Port{}, Mounts: []dockerinfo.Mount{}, Networks: []string{}}},
		Images:     []dockerinfo.Image{}, Volumes: []dockerinfo.Volume{}, Networks: []dockerinfo.Network{},
	}}
	fb.results["docker.onboarding.detect"] = dockerinfo.DetectView{Helper: dockerinfo.HelperAvailable, Detect: &dockerinfo.Detect{
		Endpoints: []dockerinfo.EndpointStatus{ep}, UnconfiguredRootless: []int{}, Projects: []dockerinfo.Project{}, InstallPackages: []string{},
		HostTimezone: "Europe/Berlin", Suggestions: dockerinfo.Suggestions{ProxyNetworks: []string{"proxy"}, PUID: &dockerinfo.ValueSuggestion{Value: "1000", Count: 3, Total: 3}},
	}}
	return fb
}

func TestDockerRoutesRequireSessionScopeCSRF(t *testing.T) {
	for _, path := range dockerPaths {
		h := newHarness(t)
		if rr := h.do("GET", path, "", nil); rr.Code != http.StatusUnauthorized {
			t.Fatalf("%s anon: %d", path, rr.Code)
		}
		h.login("reader", "reader-password-123")
		if rr := h.do("GET", path, "", packagesHeaders(h)); rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), "docker.read") {
			t.Fatalf("%s wrong scope: %d %s", path, rr.Code, rr.Body)
		}
	}
	// docker.compose.read (the older rootless Traefik discovery scope) does not grant the Docker views.
	h := harnessWith(t, dockerFake(), []string{auth.ScopeComposeRead})
	if rr := h.do("GET", dockerPaths[0], "", packagesHeaders(h)); rr.Code != http.StatusForbidden {
		t.Fatalf("docker.compose.read must not grant docker.read: %d", rr.Code)
	}
	h = harnessWith(t, dockerFake(), dockerScopes)
	for _, path := range dockerPaths {
		if rr := h.do("GET", path, "", map[string]string{"Origin": testOrigin}); rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), "csrf_rejected") {
			t.Fatalf("%s csrf: %d %s", path, rr.Code, rr.Body)
		}
		if rr := h.do("GET", path, "", map[string]string{"Origin": "http://evil.test", "X-CSRF-Token": h.csrf}); rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), "origin_rejected") {
			t.Fatalf("%s origin: %d %s", path, rr.Code, rr.Body)
		}
	}
}

func TestDockerScopeIsNotDefault(t *testing.T) {
	for _, s := range strings.Split(auth.DefaultScopes, ",") {
		if strings.TrimSpace(s) == auth.ScopeDockerRead {
			t.Fatal("docker.read must not be a default scope")
		}
	}
	if !auth.KnownScopes[auth.ScopeDockerRead] {
		t.Fatal("docker.read unknown")
	}
}

func TestDockerViewsPassThroughAndAuditCountsOnly(t *testing.T) {
	fb := dockerFake()
	h := harnessWith(t, fb, dockerScopes)
	rr := h.do("GET", "/api/v1/docker/endpoints", "", packagesHeaders(h))
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"helper":"available"`) || !strings.Contains(rr.Body.String(), `"configSource":"default"`) {
		t.Fatalf("endpoints: %d %s", rr.Code, rr.Body)
	}
	rr = h.do("GET", "/api/v1/docker/endpoints/system/inventory", "", packagesHeaders(h))
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"owner":"dockhand"`) || !strings.Contains(rr.Body.String(), `"adoptionRequired":true`) {
		t.Fatalf("inventory: %d %s", rr.Code, rr.Body)
	}
	last := fb.args[len(fb.args)-1].(map[string]string)
	if last["endpoint"] != "system" || len(last) != 1 {
		t.Fatalf("inventory args: %+v", last)
	}
	rr = h.do("GET", "/api/v1/docker/onboarding/detect", "", packagesHeaders(h))
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"proxyNetworks":["proxy"]`) || !strings.Contains(rr.Body.String(), `"hostTimezone":"Europe/Berlin"`) {
		t.Fatalf("detect: %d %s", rr.Code, rr.Body)
	}
	a := h.audit.String()
	for _, want := range []string{"docker.endpoints.read", "docker.inventory.read", "endpoint=system", "projects=1 containers=1", "docker.onboarding.detect"} {
		if !strings.Contains(a, want) {
			t.Fatalf("audit lacks %q: %s", want, a)
		}
	}
	if strings.Contains(a, "secret-stacks") || strings.Contains(a, "sonarr") {
		t.Fatalf("audit must carry counts only: %s", a)
	}
}

func TestDockerHelperStatesAreNotErrors(t *testing.T) {
	fb := dockerFake()
	fb.results["docker.endpoints.list"] = dockerinfo.EndpointList{Helper: dockerinfo.HelperDisabled, Reason: "not enabled", Endpoints: []dockerinfo.EndpointStatus{}}
	fb.results["docker.inventory"] = dockerinfo.InventoryView{Helper: dockerinfo.HelperUnavailable, Reason: "the Docker socket does not exist (is the daemon running?)"}
	h := harnessWith(t, fb, dockerScopes)
	if rr := h.do("GET", "/api/v1/docker/endpoints", "", packagesHeaders(h)); rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"helper":"disabled"`) || !strings.Contains(rr.Body.String(), `"endpoints":[]`) {
		t.Fatalf("disabled: %d %s", rr.Code, rr.Body)
	}
	if rr := h.do("GET", "/api/v1/docker/endpoints/system/inventory", "", packagesHeaders(h)); rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"helper":"unavailable"`) {
		t.Fatalf("unavailable: %d %s", rr.Code, rr.Body)
	}
}

func TestDockerRejectsBadAnswersAndIDs(t *testing.T) {
	fb := dockerFake()
	fb.results["docker.endpoints.list"] = map[string]any{"helper": "<script>", "endpoints": []any{}}
	fb.results["docker.inventory"] = dockerinfo.InventoryView{Helper: dockerinfo.HelperAvailable, Inventory: &dockerinfo.Inventory{
		Endpoint: dockerinfo.EndpointStatus{ID: "other", Label: "x", Mode: dockerinfo.ModeRootful}}}
	fb.results["docker.onboarding.detect"] = dockerinfo.DetectView{Helper: dockerinfo.HelperAvailable}
	h := harnessWith(t, fb, dockerScopes)
	for _, path := range dockerPaths {
		if rr := h.do("GET", path, "", packagesHeaders(h)); rr.Code != http.StatusBadGateway {
			t.Fatalf("%s bad answer: %d %s", path, rr.Code, rr.Body)
		}
	}
	calls := len(fb.ops)
	for _, bad := range []string{"System", "9lives", "a.b", strings.Repeat("a", 33)} {
		if rr := h.do("GET", "/api/v1/docker/endpoints/"+bad+"/inventory", "", packagesHeaders(h)); rr.Code != http.StatusBadRequest {
			t.Fatalf("id %q: %d %s", bad, rr.Code, rr.Body)
		}
	}
	if len(fb.ops) != calls {
		t.Fatal("a malformed id reached the broker")
	}
}

func TestDockerBrokerErrorsMap(t *testing.T) {
	fb := dockerFake()
	fb.errs["docker.inventory"] = &proto.Error{Code: proto.CodeNotFound, Message: "no Docker endpoint with this id is configured"}
	h := harnessWith(t, fb, dockerScopes)
	if rr := h.do("GET", "/api/v1/docker/endpoints/nope/inventory", "", packagesHeaders(h)); rr.Code != http.StatusNotFound {
		t.Fatalf("not found: %d %s", rr.Code, rr.Body)
	}
	if !strings.Contains(h.audit.String(), `"unavailable"`) {
		t.Fatalf("failure not audited: %s", h.audit.String())
	}
	fb.down = true
	if rr := h.do("GET", "/api/v1/docker/endpoints", "", packagesHeaders(h)); rr.Code != http.StatusServiceUnavailable || !strings.Contains(rr.Body.String(), "broker_unavailable") {
		t.Fatalf("broker down: %d %s", rr.Code, rr.Body)
	}
}

func TestDockerModuleDisabled404(t *testing.T) {
	h := harnessWith(t, dockerFake(), dockerScopes)
	set, err := modules.Parse([]byte(`{"version":1,"disabled":["docker"]}`))
	if err != nil {
		t.Fatal(err)
	}
	h.srv.WithModules(set)
	unknown := h.do("GET", "/api/v1/no-such-route", "", nil)
	for _, path := range dockerPaths {
		if rr := h.do("GET", path, "", nil); rr.Code != http.StatusNotFound || rr.Body.String() != unknown.Body.String() {
			t.Fatalf("%s disabled: %d %s", path, rr.Code, rr.Body)
		}
	}
}
