// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"homelab-control/backend/internal/auth"
	"homelab-control/backend/internal/broker/proto"
	"homelab-control/backend/internal/brokerclient"
	"homelab-control/backend/internal/filesperms"
)

// M12-2 ownership and permission fixes (owner 2026-12-18) and Tools → Fix
// permissions. files.permissions.plan/apply is a general file manager write
// (files.write, password re-entry); the Tools profiles only expand into the
// same targets from the saved Docker presets, and their check is read-only
// (files.read).

type permsBody struct {
	Targets              []filesperms.Target `json:"targets"`
	AcknowledgeRootOwner string              `json:"acknowledgeRootOwner,omitempty"`
	Token                string              `json:"token,omitempty"`
}

func permsAudit(ts []filesperms.Target) string {
	seen := map[string]bool{}
	var ids []string
	for _, t := range ts {
		if filesperms.ValidRootID(t.Root) && !seen[t.Root] {
			seen[t.Root] = true
			ids = append(ids, t.Root)
		}
	}
	sort.Strings(ids)
	return "targets=" + strconv.Itoa(len(ts)) + " roots=" + strings.Join(ids, ",")
}

func validPermsTargets(ts []filesperms.Target, apply bool) error {
	if len(ts) == 0 || len(ts) > filesperms.MaxTargets {
		return errors.New("between 1 and 32 targets are needed")
	}
	for _, t := range ts {
		if err := filesperms.ValidateTarget(t, apply); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) handleFilesPermissionsPlan(w http.ResponseWriter, r *http.Request, sess *auth.Session, _ string) {
	const event = "files.permissions.plan"
	var req permsBody
	if !decodeStrict(w, r, &req) {
		return
	}
	if req.Token != "" {
		writeError(w, http.StatusBadRequest, "bad_request", "a plan does not take a token")
		return
	}
	if err := validPermsTargets(req.Targets, false); err != nil {
		_ = s.auditLog(event, sess.Username, r, "rejected", "")
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if s.broker == nil {
		brokerError(w, brokerclient.ErrUnavailable)
		return
	}
	setLongWriteDeadline(w, 6*time.Minute)
	args := map[string]any{"targets": req.Targets}
	if req.AcknowledgeRootOwner != "" {
		args["acknowledge_root_owner"] = req.AcknowledgeRootOwner
	}
	var plan map[string]any
	if err := s.broker.CallWithArgs(r.Context(), "files.permissions.plan", args, actorFor(sess), &plan); err != nil {
		_ = s.auditLog(event, sess.Username, r, errCode(err), permsAudit(req.Targets))
		writeOpError(w, err)
		return
	}
	if aerr := s.auditLog(event, sess.Username, r, "success", permsAudit(req.Targets)); aerr != nil {
		writeError(w, http.StatusServiceUnavailable, "audit_unavailable", "The audit log cannot be written, so the change cannot be reviewed.")
		return
	}
	writeJSON(w, http.StatusOK, plan)
}

func (s *Server) handleFilesPermissionsApply(w http.ResponseWriter, r *http.Request, sess *auth.Session, _ string) {
	const event = "files.permissions.apply"
	var req permsBody
	if !decodeStrict(w, r, &req) {
		return
	}
	if err := validPermsTargets(req.Targets, true); err != nil {
		_ = s.auditLog(event, sess.Username, r, "rejected", "")
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if len(req.Token) > 2048 || !planTokenRE.MatchString(req.Token) {
		writeError(w, http.StatusBadRequest, "bad_request", "the plan token is missing or malformed")
		return
	}
	if s.broker == nil {
		brokerError(w, brokerclient.ErrUnavailable)
		return
	}
	actor := actorFor(sess)
	at, stepped := s.stepups.At(sess.Key, sess.Username)
	if !stepped {
		_ = s.auditLog(event, sess.Username, r, "step_up_required", permsAudit(req.Targets))
		writeError(w, http.StatusForbidden, "step_up_required", "Re-enter your password to confirm this ownership change.")
		return
	}
	actor.StepUpAt = at.Unix()
	if aerr := s.auditLog(event, sess.Username, r, "requested", permsAudit(req.Targets)); aerr != nil {
		writeError(w, http.StatusServiceUnavailable, "audit_unavailable", "The audit log cannot be written, so nothing was changed.")
		return
	}
	setLongWriteDeadline(w, 6*time.Minute)
	args := map[string]any{"targets": req.Targets, "token": req.Token}
	if req.AcknowledgeRootOwner != "" {
		args["acknowledge_root_owner"] = req.AcknowledgeRootOwner
	}
	var out map[string]any
	err := s.broker.CallWithArgs(context.WithoutCancel(r.Context()), "files.permissions.apply", args, actor, &out)
	if err != nil {
		var pe *proto.Error
		if !errors.As(err, &pe) {
			_ = s.auditLog(event, sess.Username, r, "outcome_unknown", permsAudit(req.Targets))
			writeError(w, http.StatusBadGateway, "outcome_unknown", "The privileged helper did not return a result. Run a new check before trying again.")
			return
		}
		_ = s.auditLog(event, sess.Username, r, errCode(err), permsAudit(req.Targets))
		writeOpError(w, err)
		return
	}
	outcome, _ := out["outcome"].(string)
	opID, _ := out["operation_id"].(string)
	_ = s.auditLog(event, sess.Username, r, outcome, permsAudit(req.Targets)+" op="+opID)
	writeJSON(w, http.StatusOK, out)
}

// permProfile is one Tools → Fix permissions profile (design table).
type permProfile struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Targets     string   `json:"targets"`
	OwnerMode   string   `json:"ownerAndMode"`
	Skips       []string `json:"skips"`
	Default     bool     `json:"default"`
	// NeedsPresets is true when the profile expands from the saved Docker
	// presets (onboarding must have been applied).
	NeedsPresets bool `json:"needsPresets"`
	// Parameters names the optional check fields this profile accepts.
	Parameters []string `json:"parameters"`
}

var permProfiles = []permProfile{
	{ID: "docker-safe", Name: "Docker-safe", Default: true, NeedsPresets: true, Parameters: []string{},
		Description: "Fixes container config folders (often created as root:root by Docker when a bind-mount source is missing) and the shared data and extra roots, without any world-writable mode.",
		Targets:     "The appdata root (every project's config folders), the data root and every extra root.",
		OwnerMode:   "Config: identity preset UID:GID, directories 0750, files 0640. Shared storage: identity preset UID:GID, directories 2775, files 664. Executable files keep their execute bits.",
		Skips:       []string{"Entries owned by another non-root UID (for example a database's own user), with their subtree", ".env and homecontrol.json", "Symbolic links, devices, sockets and FIFOs", "Mount points inside a folder", "Named Docker volumes (never touched)"}},
	{ID: "container-config", Name: "Container config only", NeedsPresets: true, Parameters: []string{"projects"},
		Description: "Re-owns the config folders of selected projects (or all of them) to the identity preset.",
		Targets:     "<appdataRoot>/<project> for each selected project, or the whole appdata root.",
		OwnerMode:   "As Docker-safe config: directories 0750, files 0640.",
		Skips:       []string{"As Docker-safe"}},
	{ID: "media", Name: "Media and downloads only", NeedsPresets: true, Parameters: []string{"subfolders"},
		Description: "Makes the uniform /data tree group-writable for every media app.",
		Targets:     "The data root, or chosen subfolders of it (for example media/tv).",
		OwnerMode:   "As Docker-safe shared storage: directories 2775, files 664.",
		Skips:       []string{"Config folders", "Entries owned by another non-root UID", "Mount points inside the tree"}},
	{ID: "custom", Name: "Custom", NeedsPresets: false, Parameters: []string{"custom"},
		Description: "Any folder under the file manager's roots with an owner, group and modes chosen by the operator.",
		Targets:     "One selection from the directory picker.",
		OwnerMode:   "As chosen. Modes that let every user write (777, 666) and set-user-ID are refused; UID or GID 0 needs the typed acknowledgement \"root\".",
		Skips:       []string{"Nothing by default; mount points are not crossed unless chosen"}},
}

func (s *Server) handlePermissionProfiles(w http.ResponseWriter, r *http.Request, sess *auth.Session, _ string) {
	if !s.auditedGET(w, r, sess, "Fix permissions requires an access audit logger.") {
		return
	}
	configured := false
	if s.presets != nil {
		_, configured, _ = s.loadPresets(r.Context())
	}
	if err := s.auditLog("tools.permissions.profiles", sess.Username, r, "returned", ""); err != nil {
		writeError(w, http.StatusServiceUnavailable, "audit_unavailable", "Profiles cannot be returned because their access could not be audited.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"profiles": permProfiles, "presetsConfigured": configured, "protectedPaths": filesperms.ProtectedTrees(), "protectedParents": filesperms.ProtectedParents()})
}

type permCheckBody struct {
	Profile    string             `json:"profile"`
	Projects   []string           `json:"projects,omitempty"`
	Subfolders []string           `json:"subfolders,omitempty"`
	Custom     *filesperms.Target `json:"custom,omitempty"`
}

var errNeedsPresets = errors.New("this profile uses the Docker presets; apply Docker onboarding first")

// expandProfile turns a profile into the targets a plan would change.
func expandProfile(b permCheckBody, p *DockerPresets) ([]filesperms.Target, error) {
	if b.Profile != "custom" && b.Custom != nil {
		return nil, errors.New("custom is only used with the custom profile")
	}
	if b.Profile != "container-config" && len(b.Projects) > 0 {
		return nil, errors.New("projects are only used with the container-config profile")
	}
	if b.Profile != "media" && len(b.Subfolders) > 0 {
		return nil, errors.New("subfolders are only used with the media profile")
	}
	if b.Profile == "custom" {
		if b.Custom == nil {
			return nil, errors.New("the custom profile needs a custom target")
		}
		if err := filesperms.ValidateTarget(*b.Custom, false); err != nil {
			return nil, err
		}
		return []filesperms.Target{*b.Custom}, nil
	}
	if p == nil {
		return nil, errNeedsPresets
	}
	uid, gid := p.Identity.UID, p.Identity.GID
	dm, fm := modeAppConfig, modeConfigFiles
	config := func(ref PathRef) filesperms.Target {
		return filesperms.Target{Root: ref.Root, Path: ref.Path, UID: &uid, GID: &gid, DirMode: &dm, FileMode: &fm, Recursive: true, KeepPrivateFiles: true}
	}
	sdm, sfm := modeSharedData, modeSharedFiles
	shared := func(ref PathRef) filesperms.Target {
		return filesperms.Target{Root: ref.Root, Path: ref.Path, UID: &uid, GID: &gid, DirMode: &sdm, FileMode: &sfm, Recursive: true, KeepPrivateFiles: true}
	}
	var out []filesperms.Target
	switch b.Profile {
	case "docker-safe":
		out = append(out, config(p.AppdataRoot))
		if p.DataRoot != nil {
			out = append(out, shared(*p.DataRoot))
		}
		for _, x := range p.ExtraRoots {
			out = append(out, shared(x.PathRef))
		}
	case "container-config":
		if len(b.Projects) == 0 {
			out = append(out, config(p.AppdataRoot))
		}
		for _, name := range b.Projects {
			if name == "" || strings.ContainsAny(name, "/\\\x00") || name == "." || name == ".." {
				return nil, errors.New("projects are folder names directly under the appdata root")
			}
			out = append(out, config(PathRef{Root: p.AppdataRoot.Root, Path: join(p.AppdataRoot.Path, name)}))
		}
	case "media":
		if p.DataRoot == nil {
			return nil, errors.New("no data root is configured; re-run Docker onboarding to choose one")
		}
		if len(b.Subfolders) == 0 {
			out = append(out, shared(*p.DataRoot))
		}
		for _, sub := range b.Subfolders {
			rel, err := filesperms.CleanRel(sub)
			if err != nil || rel == "." {
				return nil, errors.New("subfolders are relative paths inside the data root")
			}
			out = append(out, shared(PathRef{Root: p.DataRoot.Root, Path: join(p.DataRoot.Path, rel)}))
		}
	default:
		return nil, errors.New("unknown profile")
	}
	if len(out) > filesperms.MaxTargets {
		return nil, errors.New("too many targets; check fewer projects or subfolders at a time")
	}
	return out, nil
}

// handlePermissionCheck is the read-only Check step of Fix permissions.
func (s *Server) handlePermissionCheck(w http.ResponseWriter, r *http.Request, sess *auth.Session, _ string) {
	const event = "tools.permissions.check"
	var b permCheckBody
	if !decodeStrict(w, r, &b) {
		return
	}
	if s.audit == nil {
		writeError(w, http.StatusServiceUnavailable, "audit_unavailable", "Fix permissions requires an access audit logger.")
		return
	}
	var presets *DockerPresets
	if b.Profile != "custom" && s.presets != nil {
		if sp, ok, err := s.loadPresets(r.Context()); err == nil && ok {
			presets = &sp.DockerPresets
		}
	}
	targets, err := expandProfile(b, presets)
	if err != nil {
		_ = s.auditLog(event, sess.Username, r, "rejected", "profile="+safeProfile(b.Profile))
		if errors.Is(err, errNeedsPresets) {
			writeError(w, http.StatusConflict, "onboarding_required", err.Error())
			return
		}
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if s.broker == nil {
		brokerError(w, brokerclient.ErrUnavailable)
		return
	}
	setLongWriteDeadline(w, 6*time.Minute)
	var report map[string]any
	if err := s.broker.CallWithArgs(r.Context(), "files.permissions.check", map[string]any{"targets": targets}, actorFor(sess), &report); err != nil {
		_ = s.auditLog(event, sess.Username, r, errCode(err), "profile="+b.Profile+" "+permsAudit(targets))
		writeOpError(w, err)
		return
	}
	if aerr := s.auditLog(event, sess.Username, r, "returned", "profile="+b.Profile+" "+permsAudit(targets)); aerr != nil {
		writeError(w, http.StatusServiceUnavailable, "audit_unavailable", "The report cannot be returned because its access could not be audited.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"profile": b.Profile, "targets": targets, "report": report})
}

func safeProfile(p string) string {
	for _, x := range permProfiles {
		if x.ID == p {
			return p
		}
	}
	return "unknown"
}
