// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"net/http"
	"strconv"

	"homelab-control/backend/internal/auth"
	"homelab-control/backend/internal/dockerinfo"
)

// M12-1 read-only Docker views (ADR 0017, ADR 0008 Amendment 22, Proposed).
// hc-api has no Docker access: every view is a broker op that dials the
// opt-in hc-docker-probe helper. A disabled or failing helper is reported as
// a 200 with a helper state, so the UI can show what to do next.

func (s *Server) dockerGET(w http.ResponseWriter, r *http.Request, sess *auth.Session) bool {
	if !s.auditedGET(w, r, sess, "Docker inventory requires an access audit logger.") {
		return false
	}
	if s.broker == nil {
		writeError(w, http.StatusServiceUnavailable, "broker_unavailable", brokerDownReason)
		return false
	}
	return true
}

const dockerAuditFailed = "The Docker view cannot be returned because its access could not be audited."

func validHelperState(s string) bool {
	switch s {
	case dockerinfo.HelperAvailable, dockerinfo.HelperDisabled, dockerinfo.HelperUnavailable, dockerinfo.HelperError:
		return true
	}
	return false
}

// handleDockerEndpoints lists configured endpoints and whether each answers.
func (s *Server) handleDockerEndpoints(w http.ResponseWriter, r *http.Request, sess *auth.Session, _ string) {
	if !s.dockerGET(w, r, sess) {
		return
	}
	var out dockerinfo.EndpointList
	if err := s.broker.Call(r.Context(), "docker.endpoints.list", actorFor(sess), &out); err != nil {
		_ = s.auditLog("docker.endpoints.read", sess.Username, r, "unavailable", "")
		brokerError(w, err)
		return
	}
	if !validHelperState(out.Helper) || (out.Helper == dockerinfo.HelperAvailable && dockerinfo.ValidateEndpoints(out) != nil) {
		writeError(w, http.StatusBadGateway, "broker_error", "Unexpected response from the privileged helper.")
		return
	}
	if out.Endpoints == nil {
		out.Endpoints = []dockerinfo.EndpointStatus{}
	}
	if err := s.auditLog("docker.endpoints.read", sess.Username, r, "returned", "helper="+out.Helper+" endpoints="+strconv.Itoa(len(out.Endpoints))); err != nil {
		writeError(w, http.StatusServiceUnavailable, "audit_unavailable", dockerAuditFailed)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// handleDockerInventory returns one endpoint's read-only inventory.
func (s *Server) handleDockerInventory(w http.ResponseWriter, r *http.Request, sess *auth.Session, _ string) {
	if !s.dockerGET(w, r, sess) {
		return
	}
	id := r.PathValue("id")
	if !dockerinfo.ValidID(id) {
		writeError(w, http.StatusBadRequest, "bad_request", "Endpoint id must be lower-case letters, digits, - and _ (at most 32 characters).")
		return
	}
	var out dockerinfo.InventoryView
	if err := s.broker.CallWithArgs(r.Context(), "docker.inventory", map[string]string{"endpoint": id}, actorFor(sess), &out); err != nil {
		_ = s.auditLog("docker.inventory.read", sess.Username, r, "unavailable", "endpoint="+id)
		brokerError(w, err)
		return
	}
	if !validHelperState(out.Helper) || (out.Helper == dockerinfo.HelperAvailable && (out.Inventory == nil || out.Inventory.Endpoint.ID != id || dockerinfo.ValidateInventory(*out.Inventory) != nil)) {
		writeError(w, http.StatusBadGateway, "broker_error", "Unexpected response from the privileged helper.")
		return
	}
	detail := "endpoint=" + id + " helper=" + out.Helper
	if out.Inventory != nil {
		detail += " projects=" + strconv.Itoa(len(out.Inventory.Projects)) + " containers=" + strconv.Itoa(len(out.Inventory.Containers))
	}
	if err := s.auditLog("docker.inventory.read", sess.Username, r, "returned", detail); err != nil {
		writeError(w, http.StatusServiceUnavailable, "audit_unavailable", dockerAuditFailed)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// handleDockerDetect is the onboarding detect step. It changes nothing.
func (s *Server) handleDockerDetect(w http.ResponseWriter, r *http.Request, sess *auth.Session, _ string) {
	if !s.dockerGET(w, r, sess) {
		return
	}
	var out dockerinfo.DetectView
	if err := s.broker.Call(r.Context(), "docker.onboarding.detect", actorFor(sess), &out); err != nil {
		_ = s.auditLog("docker.onboarding.detect", sess.Username, r, "unavailable", "")
		brokerError(w, err)
		return
	}
	if !validHelperState(out.Helper) || (out.Helper == dockerinfo.HelperAvailable && (out.Detect == nil || dockerinfo.ValidateDetect(*out.Detect) != nil)) {
		writeError(w, http.StatusBadGateway, "broker_error", "Unexpected response from the privileged helper.")
		return
	}
	detail := "helper=" + out.Helper
	if out.Detect != nil {
		detail += " projects=" + strconv.Itoa(len(out.Detect.Projects))
	}
	if err := s.auditLog("docker.onboarding.detect", sess.Username, r, "returned", detail); err != nil {
		writeError(w, http.StatusServiceUnavailable, "audit_unavailable", dockerAuditFailed)
		return
	}
	writeJSON(w, http.StatusOK, out)
}
