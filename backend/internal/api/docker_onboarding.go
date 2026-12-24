// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os/user"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"homelab-control/backend/internal/auth"
	"homelab-control/backend/internal/broker/proto"
	"homelab-control/backend/internal/brokerclient"
	"homelab-control/backend/internal/containeridentity"
	"homelab-control/backend/internal/dockerinfo"
	"homelab-control/backend/internal/filesinfo"
	"homelab-control/backend/internal/filesperms"
	"homelab-control/backend/internal/hostinfo"
)

// M12-2 Docker onboarding apply (ADR 0017 item 8; design "Docker onboarding"
// and "Presets and variable matching"). hc-api validates the presets, turns
// them into the list of directories to create (identity owner; 0750 for
// stacks and app config, 2775 for shared data) and asks the broker to plan
// and apply them through hc-files-perms. The presets are saved in the state
// database only after the directories were created and verified. Re-running
// onboarding changes presets only; installed projects are never rewritten.

// PresetStore is implemented by *state.SettingsStore.
type PresetStore interface {
	Get(ctx context.Context, key string) ([]byte, bool, error)
	Put(ctx context.Context, key string, value []byte) error
}

const dockerPresetsKey = "docker.presets"

// WithPresets attaches the settings store. Without it the onboarding and
// preset routes answer 503: nothing pretends to persist.
func (s *Server) WithPresets(p PresetStore) *Server { s.presets = p; return s }

// PathRef is a directory selection: a file manager root id and a relative
// path. The browser never sends a host path.
type PathRef struct {
	Root string `json:"root"`
	Path string `json:"path"`
}

// NamedRoot is an extra root outside the media layout (backups, photos, …).
type NamedRoot struct {
	Name string `json:"name"`
	PathRef
}

// IdentityPreset is the container identity every install reuses.
type IdentityPreset struct {
	UID                uint32   `json:"uid"`
	GID                uint32   `json:"gid"`
	Umask              string   `json:"umask"`
	SupplementalGroups []uint32 `json:"supplementalGroups"`
	// Profile is an optional containeridentity profile id.
	Profile string `json:"profile,omitempty"`
}

// DockerPresets is the v1 preset set (design table "Preset set (v1)"). The
// M10 proxy preset is added when proxy writes exist.
type DockerPresets struct {
	Version        int            `json:"version"`
	Endpoint       string         `json:"endpoint"`
	Identity       IdentityPreset `json:"identity"`
	Timezone       string         `json:"timezone"`
	StacksRoot     PathRef        `json:"stacksRoot"`
	AppdataRoot    PathRef        `json:"appdataRoot"`
	DataRoot       *PathRef       `json:"dataRoot"`
	CreateDataTree bool           `json:"createDataTree"`
	ExtraRoots     []NamedRoot    `json:"extraRoots"`
	Network        string         `json:"network"`
	Restart        string         `json:"restart"`
}

// savedPresets is the stored document.
type savedPresets struct {
	DockerPresets
	UpdatedAt time.Time `json:"updatedAt"`
	UpdatedBy string    `json:"updatedBy"`
}

// Standard modes (design "Ownership and permission fixes").
const (
	modeAppConfig   filesperms.Mode = 0o750
	modeSharedData  filesperms.Mode = 0o2775
	modeConfigFiles filesperms.Mode = 0o640
	modeSharedFiles filesperms.Mode = 0o664
)

// dataTree is the uniform /data layout (design "Uniform data layout").
var dataTree = []string{
	"torrents", "torrents/movies", "torrents/tv", "torrents/music", "torrents/books",
	"usenet", "usenet/incomplete", "usenet/complete", "usenet/complete/movies", "usenet/complete/tv", "usenet/complete/music", "usenet/complete/books",
	"media", "media/movies", "media/tv", "media/music", "media/books",
}

var (
	networkNameRE   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)
	extraRootNameRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	restartPolicies = []string{"no", "always", "unless-stopped", "on-failure"}
)

const maxExtraRoots = 8

// lookupGroupName is os/user's group lookup (tests replace it).
var lookupGroupName = func(gid uint32) (string, bool) {
	g, err := user.LookupGroupId(strconv.FormatUint(uint64(gid), 10))
	if err != nil {
		return "", false
	}
	return g.Name, true
}

func (s *Server) validRef(field string, p PathRef) (PathRef, error) {
	if _, ok := s.files.Resolve(p.Root); !ok {
		return p, errors.New(field + ": choose a directory under a configured file root")
	}
	rel, err := filesperms.CleanRel(p.Path)
	if err != nil {
		return p, errors.New(field + ": " + err.Error())
	}
	if rel == "." {
		rel = ""
	}
	return PathRef{Root: p.Root, Path: rel}, nil
}

// normalize validates presets and fills defaults. It returns the first
// problem as an operator sentence.
func (s *Server) normalizePresets(p DockerPresets) (DockerPresets, error) {
	if p.Version == 0 {
		p.Version = 1
	}
	if p.Version != 1 {
		return p, errors.New("version must be 1")
	}
	if p.Endpoint == "" {
		p.Endpoint = "system"
	}
	if !dockerinfo.ValidID(p.Endpoint) {
		return p, errors.New("endpoint must be a configured endpoint id")
	}
	id := &p.Identity
	if id.UID == 0 || id.GID == 0 {
		return p, errors.New("identity: Homelab Control never configures UID or GID 0 (root) for containers")
	}
	if id.UID > containeridentity.MaxID || id.GID > containeridentity.MaxID {
		return p, errors.New("identity: UID and GID must be at most 4294967294")
	}
	if id.Umask == "" {
		id.Umask = "002"
	}
	um, err := containeridentity.ParseUmask(id.Umask)
	if err != nil {
		return p, errors.New("identity: " + err.Error())
	}
	id.Umask = um.String()
	if id.SupplementalGroups == nil {
		id.SupplementalGroups = []uint32{}
	}
	if len(id.SupplementalGroups) > containeridentity.MaxSupplementalGroups {
		return p, errors.New("identity: too many supplemental groups")
	}
	for _, g := range id.SupplementalGroups {
		if g == 0 {
			return p, errors.New("identity: GID 0 (root group) is never added as a supplemental group")
		}
		if name, ok := lookupGroupName(g); ok && slices.Contains(containeridentity.PrivilegedGroupNames, name) {
			return p, errors.New("identity: group " + name + " may grant elevated authority and is not added by onboarding")
		}
	}
	if name, ok := lookupGroupName(id.GID); ok && slices.Contains(containeridentity.PrivilegedGroupNames, name) {
		return p, errors.New("identity: group " + name + " may grant elevated authority; choose a media or shared-storage group")
	}
	if id.Profile != "" {
		if _, ok := containeridentity.ProfileByID(id.Profile); !ok {
			return p, errors.New("identity: unknown profile")
		}
	}
	if p.Timezone == "" {
		return p, errors.New("timezone is required (the host timezone by default)")
	}
	if r := hostinfo.ValidTimezoneName(p.Timezone); r != "" {
		return p, errors.New("timezone: " + r)
	}
	if p.StacksRoot, err = s.validRef("stacksRoot", p.StacksRoot); err != nil {
		return p, err
	}
	if p.AppdataRoot, err = s.validRef("appdataRoot", p.AppdataRoot); err != nil {
		return p, err
	}
	if p.DataRoot != nil {
		ref, err := s.validRef("dataRoot", *p.DataRoot)
		if err != nil {
			return p, err
		}
		p.DataRoot = &ref
	} else if p.CreateDataTree {
		return p, errors.New("createDataTree needs a dataRoot")
	}
	if p.ExtraRoots == nil {
		p.ExtraRoots = []NamedRoot{}
	}
	if len(p.ExtraRoots) > maxExtraRoots {
		return p, errors.New("at most 8 extra roots")
	}
	seen := map[string]bool{}
	for i, x := range p.ExtraRoots {
		if !extraRootNameRE.MatchString(x.Name) || seen[x.Name] {
			return p, errors.New("extraRoots: names are unique lower-case words such as backups or photos")
		}
		seen[x.Name] = true
		ref, err := s.validRef("extraRoots."+x.Name, x.PathRef)
		if err != nil {
			return p, err
		}
		p.ExtraRoots[i].PathRef = ref
	}
	if p.Network == "" {
		p.Network = "default"
	}
	if !networkNameRE.MatchString(p.Network) {
		return p, errors.New("network must be a Docker network name")
	}
	if p.Restart == "" {
		p.Restart = "unless-stopped"
	}
	if !slices.Contains(restartPolicies, p.Restart) {
		return p, errors.New("restart must be no, always, unless-stopped or on-failure")
	}
	return p, nil
}

// presetsDigest is the SHA-256 of the canonical presets document.
func presetsDigest(p DockerPresets) string {
	b, _ := json.Marshal(p)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func join(base, rel string) string {
	if base == "" {
		return rel
	}
	return base + "/" + rel
}

// onboardingDirs lists every directory onboarding creates when missing.
// Each also carries its role for the review screen.
type plannedDir struct {
	Role string `json:"role"`
	filesperms.DirSpec
}

func onboardingDirs(p DockerPresets) []plannedDir {
	uid, gid := p.Identity.UID, p.Identity.GID
	var out []plannedDir
	seen := map[string]bool{}
	add := func(role string, ref PathRef, mode filesperms.Mode) {
		k := ref.Root + "\x00" + ref.Path
		if seen[k] {
			return
		}
		seen[k] = true
		out = append(out, plannedDir{Role: role, DirSpec: filesperms.DirSpec{Root: ref.Root, Path: ref.Path, UID: uid, GID: gid, Mode: mode}})
	}
	add("stacksRoot", p.StacksRoot, modeAppConfig)
	add("appdataRoot", p.AppdataRoot, modeAppConfig)
	if p.DataRoot != nil {
		add("dataRoot", *p.DataRoot, modeSharedData)
		if p.CreateDataTree {
			for _, d := range dataTree {
				add("dataTree", PathRef{Root: p.DataRoot.Root, Path: join(p.DataRoot.Path, d)}, modeSharedData)
			}
		}
	}
	for _, x := range p.ExtraRoots {
		add("extraRoots."+x.Name, x.PathRef, modeSharedData)
	}
	return out
}

func dirSpecs(ds []plannedDir) []filesperms.DirSpec {
	out := make([]filesperms.DirSpec, len(ds))
	for i, d := range ds {
		out[i] = d.DirSpec
	}
	return out
}

type onboardingBody struct {
	Presets DockerPresets `json:"presets"`
	Token   string        `json:"token,omitempty"`
}

// dataTreeCheck is the one-filesystem check of torrents, usenet and media.
type dataTreeCheck struct {
	Checked        bool     `json:"checked"`
	SameFilesystem bool     `json:"sameFilesystem"`
	Devices        []string `json:"devices"`
	Note           string   `json:"note"`
}

type onboardingPlanResponse struct {
	Presets  DockerPresets   `json:"presets"`
	Roles    []string        `json:"roles"`
	Plan     json.RawMessage `json:"plan"`
	DataTree dataTreeCheck   `json:"dataTree"`
	// Network is recorded as a preset only; this phase does not create it.
	Network string   `json:"network"`
	Notes   []string `json:"notes"`
}

func checkDataTree(p DockerPresets, plan map[string]any) dataTreeCheck {
	out := dataTreeCheck{Devices: []string{}}
	if p.DataRoot == nil {
		out.Note = "No data root was chosen."
		return out
	}
	dirs, _ := plan["dirs"].([]any)
	want := map[string]bool{}
	for _, d := range []string{"torrents", "usenet", "media"} {
		want[join(p.DataRoot.Path, d)] = true
	}
	devs := map[string]bool{}
	for _, raw := range dirs {
		d, _ := raw.(map[string]any)
		path, _ := d["path"].(string)
		root, _ := d["root"].(string)
		dev, _ := d["device"].(string)
		if root == p.DataRoot.Root && want[path] && dev != "" {
			devs[dev] = true
		}
	}
	if len(devs) == 0 {
		out.Note = "The standard data tree was not part of this plan."
		return out
	}
	out.Checked = true
	for d := range devs {
		out.Devices = append(out.Devices, d)
	}
	slices.Sort(out.Devices)
	out.SameFilesystem = len(devs) == 1
	if out.SameFilesystem {
		out.Note = "torrents, usenet and media are on one filesystem, so imports can use hardlinks and instant moves."
	} else {
		out.Note = "torrents, usenet and media are on different filesystems: hardlinks cannot work and imports will copy."
	}
	return out
}

func (s *Server) onboardingPrecheck(w http.ResponseWriter, r *http.Request, sess *auth.Session, event string) (DockerPresets, []plannedDir, onboardingBody, bool) {
	var body onboardingBody
	if !decodeStrict(w, r, &body) {
		return DockerPresets{}, nil, body, false
	}
	if s.presets == nil {
		writeError(w, http.StatusServiceUnavailable, "state_unavailable", "The state database is not available, so presets cannot be saved.")
		return DockerPresets{}, nil, body, false
	}
	if s.broker == nil {
		brokerError(w, brokerclient.ErrUnavailable)
		return DockerPresets{}, nil, body, false
	}
	p, err := s.normalizePresets(body.Presets)
	if err != nil {
		_ = s.auditLog(event, sess.Username, r, "rejected", "")
		writeError(w, http.StatusBadRequest, "invalid_presets", err.Error())
		return DockerPresets{}, nil, body, false
	}
	return p, onboardingDirs(p), body, true
}

func onboardingAudit(p DockerPresets, dirs []plannedDir) string {
	return "dirs=" + strconv.Itoa(len(dirs)) + " data_tree=" + strconv.FormatBool(p.CreateDataTree) + " extra_roots=" + strconv.Itoa(len(p.ExtraRoots))
}

// handleDockerOnboardingPlan reviews the presets and their directories.
func (s *Server) handleDockerOnboardingPlan(w http.ResponseWriter, r *http.Request, sess *auth.Session, _ string) {
	const event = "docker.onboarding.plan"
	p, dirs, body, ok := s.onboardingPrecheck(w, r, sess, event)
	if !ok {
		return
	}
	if body.Token != "" {
		writeError(w, http.StatusBadRequest, "bad_request", "a plan does not take a token")
		return
	}
	setLongWriteDeadline(w, 6*time.Minute)
	var plan map[string]any
	args := map[string]any{"dirs": dirSpecs(dirs), "presets": presetsDigest(p)}
	if err := s.broker.CallWithArgs(r.Context(), "docker.onboarding.plan", args, actorFor(sess), &plan); err != nil {
		_ = s.auditLog(event, sess.Username, r, errCode(err), onboardingAudit(p, dirs))
		writeOpError(w, err)
		return
	}
	if aerr := s.auditLog(event, sess.Username, r, "success", onboardingAudit(p, dirs)); aerr != nil {
		writeError(w, http.StatusServiceUnavailable, "audit_unavailable", "The audit log cannot be written, so onboarding cannot be reviewed.")
		return
	}
	raw, _ := json.Marshal(plan)
	roles := make([]string, len(dirs))
	for i, d := range dirs {
		roles[i] = d.Role
	}
	writeJSON(w, http.StatusOK, onboardingPlanResponse{Presets: p, Roles: roles, Plan: raw, DataTree: checkDataTree(p, plan), Network: p.Network,
		Notes: []string{
			"Only missing directories are created. Existing directories keep their owner and mode; use Tools → Fix permissions to change them.",
			"The network is saved as a preset. Creating the shared proxy network is part of the Docker write helper (Compose lifecycle and Networks manager), not this step.",
		}})
}

// handleDockerOnboardingApply creates the reviewed directories and, when
// every one exists and verifies, saves the presets.
func (s *Server) handleDockerOnboardingApply(w http.ResponseWriter, r *http.Request, sess *auth.Session, _ string) {
	const event = "docker.onboarding.apply"
	p, dirs, body, ok := s.onboardingPrecheck(w, r, sess, event)
	if !ok {
		return
	}
	if len(body.Token) > 2048 || !planTokenRE.MatchString(body.Token) {
		writeError(w, http.StatusBadRequest, "bad_request", "the plan token is missing or malformed")
		return
	}
	actor := actorFor(sess)
	if at, stepped := s.stepups.At(sess.Key, sess.Username); stepped {
		actor.StepUpAt = at.Unix()
	}
	if aerr := s.auditLog(event, sess.Username, r, "requested", onboardingAudit(p, dirs)); aerr != nil {
		writeError(w, http.StatusServiceUnavailable, "audit_unavailable", "The audit log cannot be written, so nothing was changed.")
		return
	}
	setLongWriteDeadline(w, 10*time.Minute)
	args := map[string]any{"dirs": dirSpecs(dirs), "presets": presetsDigest(p), "token": body.Token}
	var out struct {
		OperationID string           `json:"operation_id"`
		Outcome     string           `json:"outcome"`
		Message     string           `json:"message"`
		Dirs        []map[string]any `json:"dirs"`
	}
	err := s.broker.CallWithArgs(context.WithoutCancel(r.Context()), "docker.onboarding.apply", args, actor, &out)
	if err != nil {
		var pe *proto.Error
		if !errors.As(err, &pe) {
			_ = s.auditLog(event, sess.Username, r, "outcome_unknown", onboardingAudit(p, dirs))
			writeError(w, http.StatusBadGateway, "outcome_unknown", "The privileged helper did not return a result. Review onboarding again to see which directories exist.")
			return
		}
		_ = s.auditLog(event, sess.Username, r, errCode(err), onboardingAudit(p, dirs))
		writeOpError(w, err)
		return
	}
	saved := false
	if out.Outcome == "succeeded" {
		doc, _ := json.Marshal(savedPresets{DockerPresets: p, UpdatedAt: time.Now().UTC(), UpdatedBy: sess.Username})
		if err := s.presets.Put(context.WithoutCancel(r.Context()), dockerPresetsKey, doc); err == nil {
			saved = true
			_ = s.auditLog("docker.presets.save", sess.Username, r, "success", "op="+out.OperationID)
		} else {
			_ = s.auditLog("docker.presets.save", sess.Username, r, "failed", "op="+out.OperationID)
		}
	}
	_ = s.auditLog(event, sess.Username, r, out.Outcome, onboardingAudit(p, dirs)+" op="+out.OperationID)
	if out.Dirs == nil {
		out.Dirs = []map[string]any{}
	}
	msg := out.Message
	if out.Outcome == "succeeded" && !saved {
		msg += " The presets could not be saved; run onboarding again."
	}
	writeJSON(w, http.StatusOK, map[string]any{"operation_id": out.OperationID, "outcome": out.Outcome, "message": msg, "dirs": out.Dirs, "presetsSaved": saved})
}

// loadPresets returns the saved presets; ok is false when onboarding has
// not been applied.
func (s *Server) loadPresets(ctx context.Context) (savedPresets, bool, error) {
	var out savedPresets
	if s.presets == nil {
		return out, false, errors.New("state unavailable")
	}
	b, ok, err := s.presets.Get(ctx, dockerPresetsKey)
	if err != nil || !ok {
		return out, false, err
	}
	if err := json.Unmarshal(b, &out); err != nil {
		return out, false, err
	}
	return out, true, nil
}

// handleDockerPresets returns the saved presets (or configured:false).
func (s *Server) handleDockerPresets(w http.ResponseWriter, r *http.Request, sess *auth.Session, _ string) {
	if !s.auditedGET(w, r, sess, "Docker presets require an access audit logger.") {
		return
	}
	if s.presets == nil {
		writeError(w, http.StatusServiceUnavailable, "state_unavailable", "The state database is not available.")
		return
	}
	p, ok, err := s.loadPresets(r.Context())
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "state_unavailable", "The saved presets could not be read.")
		return
	}
	if aerr := s.auditLog("docker.presets.read", sess.Username, r, "returned", "configured="+strconv.FormatBool(ok)); aerr != nil {
		writeError(w, http.StatusServiceUnavailable, "audit_unavailable", "Docker presets cannot be returned because their access could not be audited.")
		return
	}
	if !ok {
		writeJSON(w, http.StatusOK, map[string]any{"configured": false})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"configured": true, "presets": p.DockerPresets, "updatedAt": p.UpdatedAt, "updatedBy": p.UpdatedBy})
}

// setLongWriteDeadline extends the HTTP write deadline for one handler whose
// broker call can outlast the server-wide WriteTimeout (a long walk).
func setLongWriteDeadline(w http.ResponseWriter, d time.Duration) {
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(d))
}

// brokerWriteDeadline extends the HTTP write deadline past the broker
// client's own deadline for op, so the outcome of a long write reaches the
// caller instead of being cut off by the server's 120 s write timeout.
func brokerWriteDeadline(w http.ResponseWriter, op string) {
	setLongWriteDeadline(w, brokerclient.DefaultDeadline(op)+30*time.Second)
}

// handleDockerPathRoots lists the file manager roots for the directory picker.
func (s *Server) handleDockerPathRoots(w http.ResponseWriter, r *http.Request, sess *auth.Session, _ string) {
	if !s.auditedGET(w, r, sess, "The directory picker requires an access audit logger.") {
		return
	}
	roots := s.files.PublicRoots()
	if err := s.auditLog("docker.paths.roots", sess.Username, r, "returned", "roots="+strconv.Itoa(len(roots))); err != nil {
		writeError(w, http.StatusServiceUnavailable, "audit_unavailable", "Roots cannot be returned because their access could not be audited.")
		return
	}
	writeJSON(w, http.StatusOK, filesRootsResponse{Roots: roots, BrowseAvailable: s.files.BrowseAvailable()})
}

type pickerEntry struct {
	PathRef
	Info any `json:"info"`
	// Selectable is false inside the saved stacks root: those directories
	// belong to existing projects.
	Selectable bool   `json:"selectable"`
	Reason     string `json:"reason,omitempty"`
}

// handleDockerPathEntries lists subdirectories (directories only) for the picker.
func (s *Server) handleDockerPathEntries(w http.ResponseWriter, r *http.Request, sess *auth.Session, _ string) {
	if !s.auditedGET(w, r, sess, "The directory picker requires an access audit logger.") {
		return
	}
	id := r.URL.Query().Get("root")
	rel := r.URL.Query().Get("path")
	cleaned, err := filesperms.CleanRel(rel)
	if err != nil {
		filesRWError(w, filesinfo.ErrBadPath)
		return
	}
	if cleaned == "." {
		cleaned = ""
	}
	l, err := s.files.ListDirs(id, rel)
	if err != nil {
		_ = s.auditLog("docker.paths.entries", sess.Username, r, "error", filesReadDetail(id, cleaned))
		filesRWError(w, err)
		return
	}
	var stacks *PathRef
	if p, ok, _ := s.loadPresets(r.Context()); ok {
		stacks = &p.StacksRoot
	}
	entries := make([]pickerEntry, 0, len(l.Entries))
	for _, e := range l.Entries {
		pe := pickerEntry{PathRef: PathRef{Root: id, Path: join(cleaned, e.Name)}, Info: e, Selectable: true}
		if stacks != nil && stacks.Root == id && strings.HasPrefix(pe.Path, join(stacks.Path, "")) && stacks.Path != "" && pe.Path != stacks.Path {
			pe.Selectable, pe.Reason = false, "inside the stacks root (a project directory)"
		}
		entries = append(entries, pe)
	}
	if err := s.auditLog("docker.paths.entries", sess.Username, r, "returned", filesReadDetail(id, cleaned)); err != nil {
		writeError(w, http.StatusServiceUnavailable, "audit_unavailable", "The listing cannot be returned because its access could not be audited.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"root": id, "path": cleaned, "self": l.Self, "entries": entries, "omitted": l.Omitted})
}
