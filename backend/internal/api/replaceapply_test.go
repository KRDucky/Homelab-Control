// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"net/http"
	"strings"
	"testing"

	"homelab-control/backend/internal/auth"
	"homelab-control/backend/internal/broker/types"
	"homelab-control/backend/internal/replaceexec"
)

const replaceBody = `{"technology":"zfs","target":"tank","member":"vdb","new":"virtio-NEW1"}`

func replaceExecHarness(t *testing.T, scopes []string) (*harness, *fakeBroker) {
	t.Helper()
	fb := &fakeBroker{results: map[string]any{
		"storage.replace.plan": types.ReplaceReview{Token: "hcp1.abc.AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", Risk: "destructive", StepUpRequired: true, ConfirmSerial: true,
			Commands: [][]string{{"zpool", "replace", "tank", "vdb", "/dev/disk/by-id/virtio-NEW1"}}},
		"storage.replace.apply": types.ReplaceOutcome{OperationID: "op-1", Outcome: "succeeded", Message: "started",
			Steps: []replaceexec.StepResult{{Argv: []string{"zpool", "replace"}, ExitCode: 0}}},
	}}
	return harnessWith(t, fb, scopes), fb
}

func TestReplaceReviewAndApply(t *testing.T) {
	h, fb := replaceExecHarness(t, []string{auth.ScopeStorageRead, auth.ScopeStorageReplace})
	rr := h.post("/api/v1/storage/replace/review", replaceBody)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"token":"hcp1.abc.AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"`) {
		t.Fatalf("review %d %s", rr.Code, rr.Body)
	}
	if code := h.stepUp(fullPW); code != http.StatusOK {
		t.Fatalf("step-up %d", code)
	}
	body := strings.TrimSuffix(replaceBody, "}") + `,"token":"hcp1.abc.AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA","confirm_serial":"NEW1"}`
	rr = h.post("/api/v1/storage/replace/apply", body)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"outcome":"succeeded"`) {
		t.Fatalf("apply %d %s", rr.Code, rr.Body)
	}
	last := fb.actors[len(fb.actors)-1]
	if last.StepUpAt == 0 {
		t.Fatal("the step-up time did not reach the broker")
	}
	if a := h.audit.String(); !strings.Contains(a, "storage.replace.apply") || strings.Contains(a, "NEW1") || strings.Contains(a, "virtio-NEW1") {
		t.Fatalf("audit must carry the technology only: %s", a)
	}
}

func TestReplaceReviewAndApplyRefusals(t *testing.T) {
	h, _ := replaceExecHarness(t, []string{auth.ScopeStorageRead, auth.ScopeZFSRead})
	if rr := h.post("/api/v1/storage/replace/review", replaceBody); rr.Code != http.StatusForbidden {
		t.Fatalf("without storage.replace: %d", rr.Code)
	}
	h, _ = replaceExecHarness(t, []string{auth.ScopeStorageReplace})
	for name, c := range map[string]struct{ path, body string }{
		"review with token":    {"/api/v1/storage/replace/review", strings.TrimSuffix(replaceBody, "}") + `,"token":"hcp1.abc.AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}`},
		"apply without token":  {"/api/v1/storage/replace/apply", strings.TrimSuffix(replaceBody, "}") + `,"confirm_serial":"NEW1"}`},
		"apply without serial": {"/api/v1/storage/replace/apply", strings.TrimSuffix(replaceBody, "}") + `,"token":"hcp1.abc.AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}`},
		"unknown field":        {"/api/v1/storage/replace/review", `{"technology":"zfs","argv":["sh"]}`},
	} {
		if rr := h.post(c.path, c.body); rr.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, rr.Code, rr.Body)
		}
	}
	if rr := h.do("POST", "/api/v1/storage/replace/review", replaceBody, map[string]string{"Content-Type": "application/json", "Origin": testOrigin}); rr.Code != http.StatusForbidden {
		t.Fatalf("without CSRF: %d", rr.Code)
	}
}
