// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"net/http"
	"regexp"
	"strconv"

	"homelab-control/backend/internal/auth"
)

// POST /api/v1/storage/lvm/create/{plan,apply}: an LVM RAID volume group on
// blank whole disks, optionally with an SSD cache (scope storage.lvm). Every
// named disk is erased. The broker and hc-storage-apply validate everything.

type lvmDisk struct {
	ByID          string `json:"by_id"`
	IdentityKind  string `json:"identity_kind"`
	IdentityValue string `json:"identity_value"`
}

type lvmCreateRequest struct {
	VG        string    `json:"vg"`
	LV        string    `json:"lv"`
	Profile   string    `json:"profile"`
	Disks     []lvmDisk `json:"disks"`
	Cache     *lvmDisk  `json:"cache"`
	Writeback bool      `json:"writeback"`
	Confirm   []string  `json:"confirm"`
	Token     string    `json:"token"`
}

// auditLVMNameRE keeps unvalidated names out of the audit log; the helper
// enforces the real rule (storageapply.ValidLVMName).
var auditLVMNameRE = regexp.MustCompile(`^[a-z][a-z0-9_]{0,30}$`)

func (req lvmCreateRequest) call(op string) mountCall {
	audit := "vg=invalid"
	subject := "the volume group"
	if auditLVMNameRE.MatchString(req.VG) && auditLVMNameRE.MatchString(req.LV) &&
		(req.Profile == "raid1" || req.Profile == "raid5" || req.Profile == "raid6" || req.Profile == "raid10") {
		audit = "vg=" + req.VG + " lv=" + req.LV + " profile=" + req.Profile + " disks=" + strconv.Itoa(min(len(req.Disks), 99))
		if req.Cache != nil {
			audit += " cache=1"
		}
		subject = "volume group " + req.VG
	}
	args := map[string]any{"vg": req.VG, "lv": req.LV, "profile": req.Profile, "disks": req.Disks,
		"writeback": req.Writeback, "confirm": req.Confirm}
	if req.Cache != nil {
		args["cache"] = req.Cache
	}
	return mountCall{op: op, noun: "created", subject: subject, audit: audit, token: req.Token, args: args,
		check: "Check the disks with pvs, vgs and lvs before trying again."}
}

func (s *Server) handleLVMCreatePlan(w http.ResponseWriter, r *http.Request, sess *auth.Session, _ string) {
	var req lvmCreateRequest
	if decodeStrict(w, r, &req) {
		s.mountPlan(w, r, sess, req.call("storage.lvm.create.plan"))
	}
}

func (s *Server) handleLVMCreateApply(w http.ResponseWriter, r *http.Request, sess *auth.Session, _ string) {
	var req lvmCreateRequest
	if decodeStrict(w, r, &req) {
		s.mountApply(w, r, sess, req.call("storage.lvm.create.apply"))
	}
}
