// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"homelab-control/backend/internal/auth"
	"homelab-control/backend/internal/broker/proto"
	"homelab-control/backend/internal/brokerclient"
)

func TestExt4FormatRequiresItsOwnScope(t *testing.T) {
	fb := &fakeBroker{errs: map[string]error{}, results: map[string]any{}}
	h := harnessWith(t, fb, []string{auth.ScopeExt4Read})
	body := `{"by_id":"/dev/disk/by-id/virtio-mmvtestdisk01","identity_kind":"wwn","identity_value":"naa.5000cca252c8d2a1","confirm":["format"]}`
	rr := h.post("/api/v1/ext4/format/plan", body)
	if rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), "ext4.format") {
		t.Fatalf("read scope: %d %s", rr.Code, rr.Body)
	}
	if len(fb.args) != 0 {
		t.Fatal("broker called without ext4.format")
	}
}

func TestExt4FormatPlanAuditsKindOnly(t *testing.T) {
	h := harnessWith(t, &fakeBroker{errs: map[string]error{}, results: map[string]any{
		"ext4.format.plan": map[string]any{"action": "format", "risk": "destructive", "step_up_required": true, "confirmation_required": true, "token": "hcp1.aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "expires_at": "2026-11-23T00:00:00Z", "identity_kind": "wwn", "rdev": "254:0", "effect": "format", "consequences": []string{}, "warnings": []string{}},
	}}, []string{auth.ScopeExt4Format})
	body := `{"by_id":"/dev/disk/by-id/virtio-mmvtestdisk01","identity_kind":"wwn","identity_value":"naa.5000cca252c8d2a1","confirm":["format"]}`
	rr := h.post("/api/v1/ext4/format/plan", body)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"destructive"`) {
		t.Fatalf("plan: %d %s", rr.Code, rr.Body)
	}
	if strings.Contains(h.audit.String(), "virtio") || strings.Contains(h.audit.String(), "naa.") {
		t.Fatalf("audit leaked a path or identity: %s", h.audit.String())
	}
	if !strings.Contains(h.audit.String(), "kind=wwn") {
		t.Fatalf("audit: %s", h.audit.String())
	}
}

func TestExt4FormatApplyUnknownOutcome(t *testing.T) {
	h := harnessWith(t, &fakeBroker{errs: map[string]error{"ext4.format.apply": brokerclient.ErrUnavailable}, results: map[string]any{}}, []string{auth.ScopeExt4Format})
	body := `{"by_id":"/dev/disk/by-id/virtio-mmvtestdisk01","identity_kind":"wwn","identity_value":"naa.5000cca252c8d2a1","confirm":["format"],"token":"hcp1.aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}`
	rr := h.post("/api/v1/ext4/format/apply", body)
	if rr.Code != http.StatusBadGateway || !strings.Contains(rr.Body.String(), "outcome_unknown") {
		t.Fatalf("apply: %d %s", rr.Code, rr.Body)
	}
	if strings.Contains(h.audit.String(), "virtio") {
		t.Fatalf("audit leaked a path: %s", h.audit.String())
	}
}

func TestExt4FormatApplyMapsStepUp(t *testing.T) {
	h := harnessWith(t, &fakeBroker{errs: map[string]error{
		"ext4.format.apply": &proto.Error{Code: proto.CodeStepUpRequired, Message: "re-enter your password to confirm this format"},
	}, results: map[string]any{}}, []string{auth.ScopeExt4Format})
	body := `{"by_id":"/dev/disk/by-id/virtio-mmvtestdisk01","identity_kind":"wwn","identity_value":"naa.5000cca252c8d2a1","confirm":["format"],"token":"hcp1.aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}`
	rr := h.post("/api/v1/ext4/format/apply", body)
	if rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), "step_up_required") {
		t.Fatalf("step-up: %d %s", rr.Code, rr.Body)
	}
}

// The filesystem reaches the broker unchanged, and the audit names it only
// when it is one the helper formats (the broker decides whether it is valid).
func TestFormatPassesTheFilesystem(t *testing.T) {
	plan := map[string]any{"action": "format", "risk": "destructive", "step_up_required": true, "confirmation_required": true, "token": "hcp1.aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "expires_at": "2026-11-23T00:00:00Z", "identity_kind": "wwn", "rdev": "254:0", "filesystem": "xfs", "effect": "format", "consequences": []string{}, "warnings": []string{}}
	fb := &fakeBroker{errs: map[string]error{}, results: map[string]any{"ext4.format.plan": plan}}
	h := harnessWith(t, fb, []string{auth.ScopeExt4Format})
	rr := h.post("/api/v1/ext4/format/plan", `{"filesystem":"xfs","by_id":"/dev/disk/by-id/virtio-mmvtestdisk01","identity_kind":"wwn","identity_value":"naa.5000cca252c8d2a1","confirm":["format"]}`)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"filesystem":"xfs"`) {
		t.Fatalf("plan: %d %s", rr.Code, rr.Body)
	}
	if len(fb.args) != 1 || fb.args[0].(map[string]any)["filesystem"] != "xfs" {
		t.Fatalf("broker args: %#v", fb.args)
	}
	if !strings.Contains(h.audit.String(), "kind=wwn fs=xfs") {
		t.Fatalf("audit: %s", h.audit.String())
	}
	if got := ext4FormatAudit(ext4FormatRequest{IdentityKind: "wwn", Filesystem: "xfs /dev/sda"}); got != "invalid args" {
		t.Errorf("audit took an unsafe filesystem: %q", got)
	}
	if got := ext4FormatAudit(ext4FormatRequest{IdentityKind: "wwn"}); got != "kind=wwn fs=ext4" {
		t.Errorf("empty filesystem: %q", got)
	}
	// Codex review of #242, finding 6: only the closed sets reach the audit.
	for _, req := range []ext4FormatRequest{
		{IdentityKind: "wwn", Filesystem: "secret42"},
		{IdentityKind: "wwn", Filesystem: "ntfs"},
		{IdentityKind: "secret42", Filesystem: "xfs"},
		{IdentityKind: "", Filesystem: "xfs"},
	} {
		if got := ext4FormatAudit(req); got != "invalid args" {
			t.Errorf("%+v: %q", req, got)
		}
	}
	for _, fs := range []string{"ext4", "xfs", "btrfs"} {
		for _, k := range []string{"wwn", "nvme-uuid", "serial"} {
			if got := ext4FormatAudit(ext4FormatRequest{IdentityKind: k, Filesystem: fs}); got != "kind="+k+" fs="+fs {
				t.Errorf("%s %s: %q", k, fs, got)
			}
		}
	}
	if got := partitionApplyAudit(partitionApplyRequest{IdentityKind: "secret42"}); got != "invalid args" {
		t.Errorf("partition audit took an unknown kind: %q", got)
	}
}

// deadlineRecorder records the write deadline a handler sets.
type deadlineRecorder struct {
	*httptest.ResponseRecorder
	deadline time.Time
}

func (d *deadlineRecorder) SetWriteDeadline(t time.Time) error { d.deadline = t; return nil }

// Codex review of #241 round 2, finding 4: a storage write's HTTP deadline
// outlasts the broker client's own.
func TestBrokerWriteDeadlineOutlastsTheClient(t *testing.T) {
	for _, op := range []string{"ext4.format.apply", "storage.partition.apply", "storage.mount.apply", "storage.lvm.create.apply"} {
		w := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
		start := time.Now()
		brokerWriteDeadline(w, op)
		if got := w.deadline.Sub(start); got <= brokerclient.DefaultDeadline(op) || got <= 120*time.Second {
			t.Errorf("%s: write deadline %v, client %v", op, got, brokerclient.DefaultDeadline(op))
		}
	}
}
