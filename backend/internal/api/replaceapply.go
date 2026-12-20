// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"net/http"

	"homelab-control/backend/internal/auth"
	"homelab-control/backend/internal/broker/proto"
	"homelab-control/backend/internal/broker/types"
	"homelab-control/backend/internal/brokerclient"
	"homelab-control/backend/internal/replaceplan"
)

type replaceApplyRequest struct {
	replaceplan.Request
	Token         string `json:"token,omitempty"`
	ConfirmSerial string `json:"confirm_serial,omitempty"`
}

func (req replaceApplyRequest) audit() string { return "technology=" + req.Technology }

// handleReplaceReview (M9-2) asks the broker for a reviewed replacement:
// hc-storage-replace re-plans from fresh evidence and the broker issues a
// plan token bound to the exact commands. Nothing is run. Scope storage.replace.
func (s *Server) handleReplaceReview(w http.ResponseWriter, r *http.Request, sess *auth.Session, _ string) {
	var req replaceApplyRequest
	if !decodeStrict(w, r, &req) {
		return
	}
	if req.Token != "" || req.ConfirmSerial != "" {
		writeError(w, http.StatusBadRequest, "bad_request", "a review takes no token or serial")
		return
	}
	if s.broker == nil {
		brokerError(w, brokerclient.ErrUnavailable)
		return
	}
	var rv types.ReplaceReview
	if err := s.broker.CallWithArgs(r.Context(), "storage.replace.plan", req.Request, actorFor(sess), &rv); err != nil {
		s.auditLog("storage.replace.plan", sess.Username, r, errCode(err), req.audit())
		writeOpError(w, err)
		return
	}
	outcome := "reviewed"
	if rv.Token == "" {
		outcome = "refused"
	}
	if aerr := s.auditLog("storage.replace.plan", sess.Username, r, outcome, req.audit()); aerr != nil {
		writeError(w, http.StatusServiceUnavailable, "audit_unavailable", "The audit log cannot be written, so the replacement cannot be reviewed.")
		return
	}
	writeJSON(w, http.StatusOK, rv)
}

// handleReplaceApply (M9-2) runs a reviewed replacement after step-up. The
// helper checks everything again and compares the typed serial with the new
// disk's label serial before it runs anything.
func (s *Server) handleReplaceApply(w http.ResponseWriter, r *http.Request, sess *auth.Session, _ string) {
	var req replaceApplyRequest
	if !decodeStrict(w, r, &req) {
		return
	}
	if len(req.Token) > 2048 || !planTokenRE.MatchString(req.Token) || req.ConfirmSerial == "" || len(req.ConfirmSerial) > 256 {
		writeError(w, http.StatusBadRequest, "bad_request", "the plan token and the typed serial are required")
		return
	}
	if s.broker == nil {
		brokerError(w, brokerclient.ErrUnavailable)
		return
	}
	actor := actorFor(sess)
	if at, stepped := s.stepups.At(sess.Key, sess.Username); stepped {
		actor.StepUpAt = at.Unix()
	}
	if aerr := s.auditLog("storage.replace.apply", sess.Username, r, "requested", req.audit()+" req="+actor.RequestID); aerr != nil {
		writeError(w, http.StatusServiceUnavailable, "audit_unavailable", "The audit log cannot be written, so nothing was run.")
		return
	}
	var out types.ReplaceOutcome
	err := s.broker.CallWithArgs(context.WithoutCancel(r.Context()), "storage.replace.apply", req, actor, &out)
	if err != nil {
		var pe *proto.Error
		if !errors.As(err, &pe) {
			s.auditLog("storage.replace.apply", sess.Username, r, "outcome_unknown", req.audit()+" req="+actor.RequestID)
			writeError(w, http.StatusBadGateway, "outcome_unknown", "The privileged helper did not return a result, so the replacement may have started. Check the pool or array before trying again.")
			return
		}
		s.auditLog("storage.replace.apply", sess.Username, r, errCode(err), req.audit()+" req="+actor.RequestID)
		writeOpError(w, err)
		return
	}
	s.auditLog("storage.replace.apply", sess.Username, r, out.Outcome, req.audit()+" op="+out.OperationID)
	writeJSON(w, http.StatusOK, out)
}
