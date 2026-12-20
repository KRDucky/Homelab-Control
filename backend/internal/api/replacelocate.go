// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"encoding/json"
	"io"
	"net/http"
	"sort"
	"strconv"

	"homelab-control/backend/internal/auth"
	"homelab-control/backend/internal/replaceplan"
	"homelab-control/backend/internal/storagetools"
)

type replaceLocateRequest struct {
	Disk string `json:"disk"`
}

type replaceLocateResponse struct {
	Memberships []replaceplan.Membership `json:"memberships"`
	// Notes say which technologies could not be read and why.
	Notes []string `json:"notes"`
}

// handleReplaceLocate (M9 guided swap) lists the pools, arrays and Btrfs
// filesystems a disk serves, from the tools' own reports, so a replacement
// starts from the failing drive with no typed pool or member names. It reads
// only the technologies the session may read, runs nothing and writes
// nothing. Scope is storage.read; the audit detail is the count.
func (s *Server) handleReplaceLocate(w http.ResponseWriter, r *http.Request, sess *auth.Session, _ string) {
	if !auth.CheckCSRF(sess, r.Header.Get("X-CSRF-Token")) {
		writeError(w, http.StatusForbidden, "csrf_rejected", "missing or invalid CSRF token")
		return
	}
	if s.audit == nil {
		writeError(w, http.StatusServiceUnavailable, "audit_unavailable", "Locating a disk requires an access audit logger.")
		return
	}
	var req replaceLocateRequest
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || !storagetools.KName.MatchString(req.Disk) {
		writeError(w, http.StatusBadRequest, "invalid_body", "disk must be a kernel disk name such as sdb.")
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
	resp := replaceLocateResponse{Memberships: []replaceplan.Membership{}, Notes: []string{}}
	// Pools often name members by /dev/disk/by-id, which only the probe sees.
	if sess.HasScope(auth.ScopeStorageProbe) && s.broker != nil {
		if probe, ok := s.probeForPlan(r.Context(), sess, g); ok {
			mergeProbe(&g, probe)
		} else {
			resp.Notes = append(resp.Notes, "The storage probe did not answer, so members named by /dev/disk/by-id may be missed; try again in a minute.")
		}
	}
	facts := replaceplan.Facts{Graph: g}
	techs := make([]string, 0, len(replaceTech))
	for t := range replaceTech {
		techs = append(techs, t)
	}
	sort.Strings(techs)
	for _, t := range techs {
		tech := replaceTech[t]
		if !sess.HasScope(tech.scope) {
			resp.Notes = append(resp.Notes, tech.what+" was not checked: it needs "+tech.scope+".")
			continue
		}
		var reason string
		switch t {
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
		if reason != "" {
			resp.Notes = append(resp.Notes, reason)
		}
	}
	if m := replaceplan.Locate(req.Disk, facts); m != nil {
		resp.Memberships = m
	}
	if err := s.auditLog("storage.replace.locate", sess.Username, r, "located", "memberships="+strconv.Itoa(len(resp.Memberships))); err != nil {
		writeError(w, http.StatusServiceUnavailable, "audit_unavailable", "The lookup could not be audited.")
		return
	}
	writeJSON(w, http.StatusOK, resp)
}
