// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"homelab-control/backend/internal/auth"
	"homelab-control/backend/internal/sysaccount"
)

// Step-up authentication (owner decision D-3, ADR 0011 §3): a password
// re-entry that authorizes disruptive and destructive operations for five
// minutes, for this session only. Since ADR 0018 it is the sudo password
// prompt: the password goes to the broker's auth.verify (unix_chkpwd), never
// into argv, logs or the audit; privileged write ops receive only the time of
// the re-entry.

// decodeStrict decodes a small JSON body, rejecting unknown fields, trailing
// data and non-JSON content types.
func decodeStrict(w http.ResponseWriter, r *http.Request, dst any) bool {
	if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		writeError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "expected application/json")
		return false
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		writeJSONDecodeError(w, err)
		return false
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		writeJSONDecodeError(w, err)
		return false
	}
	return true
}

func writeJSONDecodeError(w http.ResponseWriter, err error) {
	var maxBytesErr *http.MaxBytesError
	if errors.As(err, &maxBytesErr) {
		writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "request body exceeds the size limit")
		return
	}
	writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
}

type stepUpRequest struct {
	Password string `json:"password"`
}

type stepUpResponse struct {
	StepUpUntil time.Time `json:"step_up_until"`
}

// handleStepUp is the sudo-password prompt (D-3, ADR 0018): it re-checks the
// session user's system password through the broker's auth.verify, which
// also requires the account to still be an administrator. Failures count
// toward the same throttle as logins. Privileged ops receive only the time
// of the re-entry, never the password.
func (s *Server) handleStepUp(w http.ResponseWriter, r *http.Request, sess *auth.Session, _ string) {
	var req stepUpRequest
	if !decodeStrict(w, r, &req) {
		return
	}
	ip := remoteIP(r)
	if req.Password == "" || len(req.Password) > maxPasswordBytes {
		s.auditLog("auth.step_up", sess.Username, r, "failure", "malformed")
		writeError(w, http.StatusForbidden, "invalid_credentials", "The sudo password is not correct.")
		return
	}
	if !s.throttle.Allowed(sess.Username, ip) {
		s.auditLog("auth.step_up", sess.Username, r, "throttled", "")
		writeError(w, http.StatusTooManyRequests, "throttled", "Too many failed attempts; try again later.")
		return
	}
	if strings.IndexByte(req.Password, 0) >= 0 {
		// Never a real password (unix_chkpwd cannot read one): a wrong
		// password, counted, and never sent to the broker.
		s.throttle.Fail(sess.Username, ip)
		s.auditLog("auth.step_up", sess.Username, r, "failure", "malformed")
		writeError(w, http.StatusForbidden, "invalid_credentials", "The sudo password is not correct.")
		return
	}
	release, ok := s.admitLogin(w)
	if !ok {
		return
	}
	defer release()
	if _, reason, ok := s.users.Authenticate(r.Context(), sess.Username, req.Password); !ok {
		s.auditLog("auth.step_up", sess.Username, r, "failure", reason)
		if refuseUnchecked(w, reason) {
			return
		}
		s.throttle.Fail(sess.Username, ip)
		if reason == auth.ReasonExpired {
			writeError(w, http.StatusForbidden, "password_expired",
				"Your password or account has expired, or the password must be changed. Fix it on the server (passwd, or chage for the account), then try again.")
			return
		}
		writeError(w, http.StatusForbidden, "invalid_credentials", "The sudo password is not correct.")
		return
	}
	s.throttle.Succeed(sess.Username, ip)
	until := s.stepups.Record(sess.Key, sess.Username)
	detail := ""
	if sess.Username == sysaccount.Root {
		detail = "root account (warned)"
	}
	s.auditLog("auth.step_up", sess.Username, r, "success", detail)
	writeJSON(w, http.StatusOK, stepUpResponse{StepUpUntil: until.UTC()})
}
