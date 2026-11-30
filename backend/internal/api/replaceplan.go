// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"encoding/json"
	"io"
	"net/http"

	"homelab-control/backend/internal/auth"
	"homelab-control/backend/internal/replaceplan"
	"homelab-control/backend/internal/storagetools"
)

// replaceTech maps a technology to its status op and read scope.
var replaceTech = map[string]struct{ op, scope, what string }{
	replaceplan.TechZFS:   {"zfs.status", auth.ScopeZFSRead, "Pool status"},
	replaceplan.TechMD:    {"mdadm.status", auth.ScopeMdadmRead, "Array status"},
	replaceplan.TechBtrfs: {"btrfs.status", auth.ScopeBtrfsRead, "Filesystem status"},
}

// handleReplacePlan (M9) plans a guided drive replacement. It reads the
// technology's status through the read-only storage helper and the storage
// graph, and returns preflight checks and the standard-tool steps. It runs
// nothing and writes nothing. Scope is storage.read plus the technology's
// own read scope. The audit detail is the technology and the outcome.
func (s *Server) handleReplacePlan(w http.ResponseWriter, r *http.Request, sess *auth.Session, _ string) {
	if !auth.CheckCSRF(sess, r.Header.Get("X-CSRF-Token")) {
		writeError(w, http.StatusForbidden, "csrf_rejected", "missing or invalid CSRF token")
		return
	}
	if s.audit == nil {
		writeError(w, http.StatusServiceUnavailable, "audit_unavailable", "A replacement plan requires an access audit logger.")
		return
	}
	var req replaceplan.Request
	dec := json.NewDecoder(io.LimitReader(r.Body, 4<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		s.refuseReplacePlan(w, r, sess, http.StatusBadRequest, "invalid_body", "The replacement request is not valid JSON.")
		return
	}
	tech, ok := replaceTech[req.Technology]
	if !ok {
		s.refuseReplacePlan(w, r, sess, http.StatusBadRequest, "invalid_technology", "technology must be zfs, md or btrfs.")
		return
	}
	if !sess.HasScope(tech.scope) {
		s.refuseReplacePlan(w, r, sess, http.StatusForbidden, "forbidden", "Planning this replacement also needs "+tech.scope+".")
		return
	}
	if s.storageCollect == nil {
		writeError(w, http.StatusServiceUnavailable, "storage_unavailable", "The storage inventory is not available.")
		return
	}
	g, err := s.storageCollect(r.Context())
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "storage_unavailable", "The storage inventory could not be read.")
		return
	}
	facts := replaceplan.Facts{Graph: g}
	reason := ""
	switch req.Technology {
	case replaceplan.TechZFS:
		st := toolReport[storagetools.ZFSReport](r.Context(), s, sess, tech.op, true, "", tech.what)
		facts.ZFS, reason = st.Report, st.Reason
	case replaceplan.TechMD:
		st := toolReport[storagetools.MdReport](r.Context(), s, sess, tech.op, true, "", tech.what)
		facts.MD, reason = st.Report, st.Reason
	case replaceplan.TechBtrfs:
		st := toolReport[storagetools.BtrfsReport](r.Context(), s, sess, tech.op, true, "", tech.what)
		facts.Btrfs, reason = st.Report, st.Reason
	}
	report := replaceplan.Plan(req, facts)
	if reason != "" {
		report.Notes = append(report.Notes, reason)
	}
	outcome := "rejected"
	if report.OK {
		outcome = "planned"
	}
	if err := s.auditLog("storage.replace.plan", sess.Username, r, outcome, "technology="+req.Technology); err != nil {
		writeError(w, http.StatusServiceUnavailable, "audit_unavailable", "The replacement plan could not be audited.")
		return
	}
	writeJSON(w, http.StatusOK, report)
}

func (s *Server) refuseReplacePlan(w http.ResponseWriter, r *http.Request, sess *auth.Session, code int, id, msg string) {
	if err := s.auditLog("storage.replace.plan", sess.Username, r, "refused", id); err != nil {
		writeError(w, http.StatusServiceUnavailable, "audit_unavailable", "The replacement plan could not be audited.")
		return
	}
	writeError(w, code, id, msg)
}
