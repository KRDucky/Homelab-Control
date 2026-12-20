// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"homelab-control/backend/internal/auth"
	"homelab-control/backend/internal/filesinfo"
)

type memPresets struct{ m map[string][]byte }

func (p *memPresets) Get(_ context.Context, k string) ([]byte, bool, error) {
	v, ok := p.m[k]
	return v, ok, nil
}

func (p *memPresets) Put(_ context.Context, k string, v []byte) error {
	p.m[k] = v
	return nil
}

// permsHarness has a fake broker, one file root "lab" (labelled fixture
// tree) and an in-memory preset store.
func permsHarness(t *testing.T, scopes []string) (*harness, *fakeBroker, *memPresets) {
	t.Helper()
	fb := newFake()
	h := harnessWith(t, fb, scopes)
	set := filesinfo.LoadOrFailClosed(writeFilesJSON(t, filesJail(t)), false)
	if !set.BrowseAvailable() {
		t.Fatal(set.Reason)
	}
	h.srv.WithFiles(set)
	ps := &memPresets{m: map[string][]byte{}}
	h.srv.WithPresets(ps)
	return h, fb, ps
}

const presetsJSON = `{"identity":{"uid":1000,"gid":1000},"timezone":"Europe/Berlin","stacksRoot":{"root":"lab","path":"stacks"},"appdataRoot":{"root":"lab","path":"appdata"},"dataRoot":{"root":"lab","path":"data"},"createDataTree":true,"extraRoots":[{"name":"backups","root":"lab","path":"backups"}]}`

func TestOnboardingScopesValidationAndAudit(t *testing.T) {
	h, _, _ := permsHarness(t, []string{auth.ScopeDockerRead})
	if rr := h.post("/api/v1/docker/onboarding/plan", `{"presets":`+presetsJSON+`}`); rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), "docker.configure") {
		t.Fatalf("docker.read is not docker.configure: %d %s", rr.Code, rr.Body)
	}
	h, fb, _ := permsHarness(t, []string{auth.ScopeDockerConfigure})
	for name, bad := range map[string]string{
		"uid 0":         strings.Replace(presetsJSON, `"uid":1000`, `"uid":0`, 1),
		"unknown root":  strings.Replace(presetsJSON, `{"root":"lab","path":"stacks"}`, `{"root":"nope","path":"stacks"}`, 1),
		"escape":        strings.Replace(presetsJSON, `"path":"stacks"`, `"path":"../etc"`, 1),
		"absolute":      strings.Replace(presetsJSON, `"path":"stacks"`, `"path":"/etc"`, 1),
		"supp gid 0":    strings.Replace(presetsJSON, `"gid":1000}`, `"gid":1000,"supplementalGroups":[0]}`, 1),
		"bad timezone":  strings.Replace(presetsJSON, `Europe/Berlin`, `../../etc/passwd`, 1),
		"tree, no data": strings.Replace(presetsJSON, `"dataRoot":{"root":"lab","path":"data"},`, ``, 1),
	} {
		rr := h.post("/api/v1/docker/onboarding/plan", `{"presets":`+bad+`}`)
		if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "invalid_presets") {
			t.Errorf("%s: %d %s", name, rr.Code, rr.Body)
		}
	}
	for _, op := range fb.ops {
		if op == "docker.onboarding.plan" {
			t.Fatal("broker called for invalid presets")
		}
	}
	fb.results["docker.onboarding.plan"] = map[string]any{"helper": "available", "ready": true, "risk": "reversible", "token": validToken,
		"dirs": []map[string]any{{"root": "lab", "path": "data/torrents", "device": "8:1"}, {"root": "lab", "path": "data/usenet", "device": "8:1"}, {"root": "lab", "path": "data/media", "device": "8:2"}}}
	rr := h.post("/api/v1/docker/onboarding/plan", `{"presets":`+presetsJSON+`}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("plan: %d %s", rr.Code, rr.Body)
	}
	var plan onboardingPlanResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &plan); err != nil {
		t.Fatal(err)
	}
	if plan.DataTree.SameFilesystem || !plan.DataTree.Checked || plan.Presets.Restart != "unless-stopped" || plan.Presets.Identity.Umask != "002" || plan.Network != "default" {
		t.Fatalf("plan: %+v", plan)
	}
	args := fb.args[len(fb.args)-1].(map[string]any)
	dirs, _ := json.Marshal(args["dirs"])
	for _, want := range []string{`"path":"stacks","uid":1000,"gid":1000,"mode":"0750"`, `"path":"data/usenet/complete/tv","uid":1000,"gid":1000,"mode":"2775"`, `"path":"backups"`} {
		if !strings.Contains(string(dirs), want) {
			t.Errorf("dirs lack %s: %s", want, dirs)
		}
	}
	if len(plan.Roles) != 21 {
		t.Fatalf("roles: %d %v", len(plan.Roles), plan.Roles)
	}
	if strings.Contains(h.audit.String(), "stacks") || strings.Contains(h.audit.String(), "Europe") {
		t.Fatalf("audit leaked preset values: %s", h.audit)
	}
}

func TestOnboardingApplySavesPresetsOnlyOnSuccess(t *testing.T) {
	h, fb, ps := permsHarness(t, []string{auth.ScopeDockerConfigure, auth.ScopeDockerRead})
	apply := `{"presets":` + presetsJSON + `,"token":"` + validToken + `"}`
	fb.results["docker.onboarding.apply"] = map[string]any{"operation_id": "op1", "outcome": "failed", "message": "Created 0 directories; 1 failed."}
	if rr := h.post("/api/v1/docker/onboarding/apply", apply); rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"presetsSaved":false`) {
		t.Fatalf("failed apply: %d %s", rr.Code, rr.Body)
	}
	if len(ps.m) != 0 {
		t.Fatal("presets saved after a failed apply")
	}
	if rr := h.do("GET", "/api/v1/docker/presets", "", packagesHeaders(h)); !strings.Contains(rr.Body.String(), `"configured":false`) {
		t.Fatalf("presets: %s", rr.Body)
	}
	fb.results["docker.onboarding.apply"] = map[string]any{"operation_id": "op2", "outcome": "succeeded", "message": "Created 21 directories; 0 failed."}
	if rr := h.post("/api/v1/docker/onboarding/apply", apply); rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"presetsSaved":true`) {
		t.Fatalf("apply: %d %s", rr.Code, rr.Body)
	}
	rr := h.do("GET", "/api/v1/docker/presets", "", packagesHeaders(h))
	if !strings.Contains(rr.Body.String(), `"configured":true`) || !strings.Contains(rr.Body.String(), `"updatedBy":"full"`) {
		t.Fatalf("presets: %s", rr.Body)
	}
	if rr := h.post("/api/v1/docker/onboarding/apply", `{"presets":`+presetsJSON+`}`); rr.Code != http.StatusBadRequest {
		t.Fatalf("apply without token: %d", rr.Code)
	}
}

func TestFilesPermissionsNeedWriteScopeAndStepUp(t *testing.T) {
	body := `{"targets":[{"root":"lab","path":"sub","uid":1000,"gid":1000,"dirMode":"0750","fileMode":"0640","recursive":true}]}`
	h, _, _ := permsHarness(t, []string{auth.ScopeFilesRead})
	if rr := h.post("/api/v1/files/permissions/plan", body); rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), "files.write") {
		t.Fatalf("files.read planned: %d %s", rr.Code, rr.Body)
	}
	h, fb, _ := permsHarness(t, []string{auth.ScopeFilesWrite})
	for _, bad := range []string{
		`{"targets":[{"root":"lab","path":"sub","dirMode":"0777"}]}`,
		`{"targets":[{"root":"lab","path":"sub","fileMode":"4755"}]}`,
		`{"targets":[{"root":"lab","path":"/etc","uid":1}]}`,
		`{"targets":[{"root":"lab","path":"sub"}]}`,
		`{"targets":[]}`,
	} {
		if rr := h.post("/api/v1/files/permissions/plan", bad); rr.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", bad, rr.Code, rr.Body)
		}
	}
	fb.results["files.permissions.plan"] = map[string]any{"helper": "available", "ready": true, "token": validToken, "expect": []string{"abc"}}
	if rr := h.post("/api/v1/files/permissions/plan", body); rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), validToken) {
		t.Fatalf("plan: %d %s", rr.Code, rr.Body)
	}
	apply := `{"targets":[{"root":"lab","path":"sub","uid":1000,"gid":1000,"dirMode":"0750","fileMode":"0640","recursive":true,"expect":"abc"}],"token":"` + validToken + `"}`
	if rr := h.post("/api/v1/files/permissions/apply", apply); rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), "step_up_required") {
		t.Fatalf("apply without step-up: %d %s", rr.Code, rr.Body)
	}
	for _, op := range fb.ops {
		if op == "files.permissions.apply" {
			t.Fatal("broker called without step-up")
		}
	}
	if code := h.stepUp("full-password-1234"); code != http.StatusOK {
		t.Fatalf("step-up: %d", code)
	}
	fb.results["files.permissions.apply"] = map[string]any{"operation_id": "op9", "outcome": "succeeded", "message": "Changed 3 entries; 0 failed; 0 targets refused."}
	if rr := h.post("/api/v1/files/permissions/apply", apply); rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "succeeded") {
		t.Fatalf("apply: %d %s", rr.Code, rr.Body)
	}
	if strings.Contains(h.audit.String(), `"sub"`) || strings.Contains(h.audit.String(), "path=sub") {
		t.Fatalf("audit leaked a path: %s", h.audit)
	}
	if !strings.Contains(h.audit.String(), "targets=1 roots=lab") {
		t.Fatalf("audit: %s", h.audit)
	}
}

func TestFixPermissionsProfilesExpandFromPresets(t *testing.T) {
	h, fb, ps := permsHarness(t, []string{auth.ScopeFilesRead})
	rr := h.do("GET", "/api/v1/tools/permissions/profiles", "", packagesHeaders(h))
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"docker-safe"`) || !strings.Contains(rr.Body.String(), `"presetsConfigured":false`) || !strings.Contains(rr.Body.String(), "/var/lib/docker") {
		t.Fatalf("profiles: %d %s", rr.Code, rr.Body)
	}
	if rr := h.post("/api/v1/tools/permissions/check", `{"profile":"docker-safe"}`); rr.Code != http.StatusConflict || !strings.Contains(rr.Body.String(), "onboarding_required") {
		t.Fatalf("no presets: %d %s", rr.Code, rr.Body)
	}
	ps.m[dockerPresetsKey] = []byte(`{"version":1,"endpoint":"system","identity":{"uid":1000,"gid":100,"umask":"002","supplementalGroups":[]},"timezone":"UTC","stacksRoot":{"root":"lab","path":"stacks"},"appdataRoot":{"root":"lab","path":"appdata"},"dataRoot":{"root":"lab","path":"data"},"createDataTree":true,"extraRoots":[],"network":"default","restart":"unless-stopped","updatedAt":"2026-12-18T00:00:00Z","updatedBy":"full"}`)
	fb.results["files.permissions.check"] = map[string]any{"helper": "available", "targets": []any{}}
	rr = h.post("/api/v1/tools/permissions/check", `{"profile":"docker-safe"}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("check: %d %s", rr.Code, rr.Body)
	}
	for _, want := range []string{`"path":"appdata","uid":1000,"gid":100,"dirMode":"0750","fileMode":"0640","recursive":true`, `"path":"data","uid":1000,"gid":100,"dirMode":"2775","fileMode":"0664"`, `"keepPrivateFiles":true`} {
		if !strings.Contains(rr.Body.String(), want) {
			t.Errorf("targets lack %s: %s", want, rr.Body)
		}
	}
	rr = h.post("/api/v1/tools/permissions/check", `{"profile":"container-config","projects":["sonarr","radarr"]}`)
	if !strings.Contains(rr.Body.String(), `"path":"appdata/sonarr"`) || !strings.Contains(rr.Body.String(), `"path":"appdata/radarr"`) {
		t.Fatalf("projects: %s", rr.Body)
	}
	for _, bad := range []string{`{"profile":"container-config","projects":["../etc"]}`, `{"profile":"media","subfolders":["/etc"]}`, `{"profile":"nope"}`, `{"profile":"docker-safe","projects":["x"]}`} {
		if rr := h.post("/api/v1/tools/permissions/check", bad); rr.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", bad, rr.Code, rr.Body)
		}
	}
	if rr := h.post("/api/v1/tools/permissions/check", `{"profile":"custom","custom":{"root":"lab","path":"sub","dirMode":"0755"}}`); rr.Code != http.StatusOK {
		t.Fatalf("custom: %d %s", rr.Code, rr.Body)
	}
}

func TestDirectoryPickerListsDirectoriesOnly(t *testing.T) {
	h, _, _ := permsHarness(t, []string{auth.ScopeFilesRead})
	if rr := h.do("GET", "/api/v1/docker/paths/entries?root=lab", "", packagesHeaders(h)); rr.Code != http.StatusForbidden {
		t.Fatalf("files.read is not docker.configure: %d", rr.Code)
	}
	h, _, _ = permsHarness(t, []string{auth.ScopeDockerConfigure})
	rr := h.do("GET", "/api/v1/docker/paths/entries?root=lab", "", packagesHeaders(h))
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"path":"sub"`) || strings.Contains(rr.Body.String(), "readme.txt") || strings.Contains(rr.Body.String(), "escape") {
		t.Fatalf("entries: %d %s", rr.Code, rr.Body)
	}
	if rr := h.do("GET", "/api/v1/docker/paths/entries?root=lab&path=escape", "", packagesHeaders(h)); rr.Code == http.StatusOK {
		t.Fatalf("listed through a symlink: %s", rr.Body)
	}
	if rr := h.do("GET", "/api/v1/docker/paths/entries?root=lab&path=../", "", packagesHeaders(h)); rr.Code == http.StatusOK {
		t.Fatal("escaped the root")
	}
	if rr := h.do("GET", "/api/v1/docker/paths/roots", "", packagesHeaders(h)); rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"id":"lab"`) || strings.Contains(rr.Body.String(), "/") && strings.Contains(rr.Body.String(), "jail") {
		t.Fatalf("roots: %s", rr.Body)
	}
}

func TestNewScopesAreNotDefault(t *testing.T) {
	for _, s := range strings.Split(auth.DefaultScopes, ",") {
		if strings.TrimSpace(s) == auth.ScopeDockerConfigure {
			t.Fatal("docker.configure must not be a default scope")
		}
	}
}
