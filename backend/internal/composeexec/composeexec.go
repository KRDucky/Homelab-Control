// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

// Package composeexec is the hc-docker-compose helper (M12-2, ADR 0008
// Amendment 23, Proposed): Compose lifecycle, adoption and the YAML/ENV
// editor for one project at a time.
//
// Every call resolves the project afresh: the endpoint from the root-owned
// docker.json, the project's containers and volumes through the GET-only
// dockerprobe client, its directory and compose files from Compose's labels
// (or the adoption record, or the stacks root for HomeControl's own stopped
// projects), its owner from evidence and the SHA-256 of every file. Writes
// are refused unless the project is HomeControl's own or adopted with
// unchanged files. A review returns a digest of everything it depended on;
// an apply recomputes it and runs only when it is equal. Commands are closed
// docker compose argv templates (argv.go). .env values never leave the
// helper except through reveal. Command diagnostics are withheld.
package composeexec

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"homelab-control/backend/internal/composeinfo"
	"homelab-control/backend/internal/dockerinfo"
	"homelab-control/backend/internal/dockerprobe"
)

// Command budgets.
const (
	configTimeout = 30 * time.Second
	shortTimeout  = 3 * time.Minute
	longTimeout   = 10 * time.Minute
)

// Cmd is one command for the runner.
type Cmd struct {
	Argv    []string
	Env     []string
	Dir     string
	UID     int // -1: run as the helper (root)
	GID     int
	Timeout time.Duration
}

// Runner runs one grammar-checked command and returns its exit status and
// the tail of its combined output.
type Runner func(ctx context.Context, c Cmd) (int, string, error)

// Helper holds the helper's dependencies; tests replace them.
type Helper struct {
	Probe    *dockerprobe.Probe
	StateDir string
	Run      Runner
	Now      func() time.Time
	// Facts reads a project's containers and volumes (default: the probe).
	Facts func(ctx context.Context, e dockerinfo.EndpointConfig, project string) (dockerprobe.ProjectFacts, error)
	// PrimaryGID resolves a rootless endpoint user's primary group.
	PrimaryGID func(uid int) (int, error)
	// Chown is false in tests run as an ordinary user.
	Chown bool
}

// New returns the production helper.
func New() *Helper {
	h := &Helper{Probe: dockerprobe.New(), StateDir: StateDir, Run: execRun, Now: time.Now, Chown: true}
	h.PrimaryGID = func(uid int) (int, error) {
		u, err := user.LookupId(strconv.Itoa(uid))
		if err != nil {
			return 0, err
		}
		return strconv.Atoi(u.Gid)
	}
	return h
}

// StateDir is the helper's own state (systemd StateDirectory=).
const StateDir = "/var/lib/homelab-control-docker"

// project is one resolved Compose project.
type project struct {
	info    composeinfo.Project
	ep      dockerinfo.EndpointConfig
	cfg     dockerinfo.Config
	dir     string
	compose []string
	root    *os.Root
	facts   dockerprobe.ProjectFacts
	rec     *composeinfo.AdoptionRecord
	envText string
	env     composeinfo.EnvDoc
	envErr  string
}

func (p *project) close() {
	if p.root != nil {
		p.root.Close()
	}
}

type refusal struct {
	msg      string
	notFound bool
}

func (r *refusal) Error() string { return r.msg }

func refuse(format string, a ...any) error { return &refusal{msg: fmt.Sprintf(format, a...)} }

// Handle answers one request. Failures are refusals in the result, never an
// error body with Docker's or the system's own text.
func (h *Helper) Handle(ctx context.Context, req composeinfo.Request) composeinfo.Result {
	res := composeinfo.Result{Version: composeinfo.ProtocolVersion}
	if err := req.Validate(); err != nil {
		res.Refused = err.Error()
		return res
	}
	pr, err := h.resolve(ctx, req)
	if err != nil {
		var r *refusal
		if errors.As(err, &r) {
			res.Refused, res.NotFound = r.msg, r.notFound
		} else {
			res.Refused = "the project could not be resolved"
		}
		return res
	}
	defer pr.close()
	res.Project = &pr.info
	switch req.Kind {
	case composeinfo.KindSource:
		err = h.source(pr, &res)
	case composeinfo.KindReveal:
		err = h.reveal(pr, req, &res)
	case composeinfo.KindLifecycle, composeinfo.KindDestroy:
		err = h.lifecycle(ctx, pr, req, &res)
	case composeinfo.KindAdopt:
		err = h.adopt(pr, req, &res)
	case composeinfo.KindEdit:
		err = h.edit(ctx, pr, req, &res)
	}
	if err != nil {
		var r *refusal
		if errors.As(err, &r) {
			res.Refused = r.msg
		} else {
			res.Refused = "the request failed: " + err.Error()
		}
		res.Digest = ""
	}
	return res
}

var composeNames = []string{"compose.yaml", "compose.yml", "docker-compose.yaml", "docker-compose.yml"}

func (h *Helper) resolve(ctx context.Context, req composeinfo.Request) (*project, error) {
	cfg, _, err := h.Probe.LoadConfig()
	if err != nil {
		return nil, refuse("%s", err.Error())
	}
	ep, ok := cfg.Endpoint(req.Endpoint)
	if !ok {
		return nil, &refusal{msg: "no Docker endpoint with this id is configured", notFound: true}
	}
	store, err := h.Probe.LoadAdoptions()
	if err != nil {
		return nil, refuse("%s", err.Error())
	}
	factsFn := h.Facts
	if factsFn == nil {
		factsFn = h.Probe.ProjectFacts
	}
	facts, err := factsFn(ctx, ep, req.Project)
	if err != nil {
		return nil, refuse("the Docker endpoint is unavailable: %s", err.Error())
	}
	pr := &project{ep: ep, cfg: cfg, facts: facts}
	pr.info = composeinfo.Project{Endpoint: ep.ID, Name: req.Project, Evidence: []string{}, Files: []composeinfo.FileInfo{}, Services: []string{}}
	rec, hasRec := store.Find(ep.ID, req.Project)
	filesBlock := ""
	svc := map[string]bool{}
	if len(facts.Containers) > 0 {
		first := facts.Containers[0]
		for _, c := range facts.Containers {
			if c.WorkingDir != first.WorkingDir {
				return nil, refuse("the project's containers name different working directories; HomeControl does not change it")
			}
			if c.ConfigFiles != first.ConfigFiles {
				filesBlock = "the project's containers were created from different compose files"
			}
			if c.EnvFiles != "" && c.EnvFiles != first.WorkingDir+"/"+composeinfo.EnvFile {
				filesBlock = "the project was started with another --env-file than .env; HomeControl does not change it"
			}
			pr.info.Containers++
			if c.State == "running" {
				pr.info.Running++
			}
			if composeinfo.ValidService(c.Service) {
				svc[c.Service] = true
			}
		}
		pr.dir = first.WorkingDir
		if !cleanDir(pr.dir) {
			return nil, refuse("the project has no usable working directory label")
		}
		files, err := dockerprobe.RelConfigFiles(pr.dir, first.ConfigFiles)
		if err != nil {
			filesBlock = err.Error()
		}
		pr.compose = files
	} else if hasRec {
		pr.dir = rec.WorkingDir
		for _, f := range rec.Files {
			if f.Path != composeinfo.EnvFile {
				pr.compose = append(pr.compose, f.Path)
			}
		}
	} else if cfg.StacksRoot != "" {
		pr.dir = filepath.Join(cfg.StacksRoot, req.Project)
		if owner, _ := h.Probe.ClassifyDir(pr.dir, cfg); owner != dockerinfo.OwnerHomeControl {
			return nil, &refusal{msg: "no Compose project with this name on this endpoint", notFound: true}
		}
	} else {
		return nil, &refusal{msg: "no Compose project with this name on this endpoint", notFound: true}
	}
	if hasRec && rec.WorkingDir == pr.dir {
		pr.rec = &rec
	} else if hasRec {
		pr.info.Evidence = append(pr.info.Evidence, "an adoption record exists for another directory; it does not apply")
	}
	pr.info.WorkingDir = pr.dir
	owner, evidence := h.Probe.ClassifyDir(pr.dir, cfg)
	pr.info.Owner = owner
	pr.info.Evidence = append(evidence, pr.info.Evidence...)
	root, err := os.OpenRoot(h.Probe.HostPath(pr.dir))
	if err != nil {
		return nil, refuse("the project directory cannot be opened")
	}
	pr.root = root
	// A rootless endpoint's labels are written by an unprivileged user, so the
	// directory they name is only trusted when that user owns it. The check is
	// on the opened directory, after any symlink in its path, so a label (or a
	// retargeted link) cannot point this root helper at another user's files.
	if st, err := root.Lstat("."); err != nil || !pr.ownedByEndpoint(st) {
		root.Close()
		return nil, refuse("the project directory is not owned by the rootless endpoint's user; HomeControl does not open it")
	}
	if len(pr.compose) == 0 && filesBlock == "" {
		for _, n := range composeNames {
			if st, err := root.Lstat(n); err == nil && st.Mode().IsRegular() {
				pr.compose = []string{n}
				break
			}
		}
		if len(pr.compose) == 0 {
			root.Close()
			return nil, refuse("the project directory has no compose.yaml")
		}
	}
	if filesBlock == "" {
		files, err := dockerprobe.HashProjectFiles(root, pr.compose)
		if err != nil {
			root.Close()
			return nil, refuse("%s", err.Error())
		}
		pr.info.Files = files
		h.loadEnv(pr)
	}
	pr.info.Services = sortedKeys(svc)
	if pr.rec != nil && owner != dockerinfo.OwnerHomeControl {
		changed := []string{}
		if filesBlock == "" {
			changed = pr.rec.Compare(pr.info.Files)
		}
		pr.info.Adoption = &composeinfo.Adoption{AdoptedAt: pr.rec.AdoptedAt, AdoptedBy: pr.rec.AdoptedBy, OwnerAtAdoption: pr.rec.OwnerAtAdoption,
			Current: filesBlock == "" && len(changed) == 0, Changed: changed}
	}
	switch {
	case filesBlock != "":
		pr.info.WriteBlock = filesBlock
	case owner == dockerinfo.OwnerHomeControl:
		pr.info.Writable = true
	case pr.info.Adoption != nil && pr.info.Adoption.Current:
		pr.info.Writable = true
	case pr.info.Adoption != nil:
		pr.info.WriteBlock = "the project's files changed since it was adopted (" + strings.Join(pr.info.Adoption.Changed, ", ") +
			"); review the changes and adopt it again before HomeControl changes it"
	default:
		pr.info.WriteBlock = "the project is managed by " + owner + "; adopt it before HomeControl changes it"
	}
	return pr, nil
}

func cleanDir(d string) bool {
	return filepath.IsAbs(d) && filepath.Clean(d) == d && d != "/" && len(d) <= dockerinfo.MaxString && !strings.ContainsAny(d, "\x00\n,")
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (h *Helper) loadEnv(pr *project) {
	var f composeinfo.FileInfo
	for _, x := range pr.info.Files {
		if x.Kind == "env" {
			f = x
		}
	}
	if !f.Exists {
		return
	}
	if f.Size > composeinfo.MaxEnvBytes {
		pr.envErr = ".env is larger than 64 KiB; edit it by hand"
		return
	}
	b, err := readSmall(pr, composeinfo.EnvFile, composeinfo.MaxEnvBytes)
	if errors.Is(err, errNotOwned) {
		pr.envErr = ".env is " + errNotOwned.Error() + "; HomeControl does not read it"
		return
	}
	if err != nil || composeinfo.Hash(b) != f.SHA256 {
		pr.envErr = ".env changed while it was read; try again"
		return
	}
	pr.envText = string(b)
	pr.env = composeinfo.ParseEnv(pr.envText)
}

// ownedByEndpoint reports whether st may be read or replaced for this
// project: always on a rootful endpoint (its users are root-equivalent), and
// on a rootless one only when the endpoint's user owns it.
func (p *project) ownedByEndpoint(st os.FileInfo) bool {
	if p.ep.Mode != dockerinfo.ModeRootless {
		return true
	}
	s, ok := st.Sys().(*syscall.Stat_t)
	return ok && int(s.Uid) == p.ep.UID
}

// readSmall reads a project file without following a final symlink. On a
// rootless endpoint the open file must belong to the endpoint's user, so a
// hard link to someone else's file is not read with root's rights.
func readSmall(pr *project, rel string, max int64) ([]byte, error) {
	f, err := pr.root.OpenFile(rel, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !pr.ownedByEndpoint(st) {
		return nil, errNotOwned
	}
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return b[:max], errTooLarge
	}
	return b, nil
}

var (
	errTooLarge = errors.New("too large")
	errNotOwned = errors.New("not owned by the rootless endpoint's user")
)

// ---- reads -------------------------------------------------------------------

func (h *Helper) source(pr *project, res *composeinfo.Result) error {
	if len(pr.info.Files) == 0 {
		return refuse("%s", pr.info.WriteBlock)
	}
	src := &composeinfo.Source{Files: []composeinfo.FileContent{}, Env: composeinfo.EnvView{Path: composeinfo.EnvFile, Entries: []composeinfo.EnvEntry{}}}
	for _, f := range pr.info.Files {
		if f.Kind != "compose" {
			src.Env.Exists, src.Env.SHA256 = f.Exists, f.SHA256
			continue
		}
		b, err := readSmall(pr, f.Path, composeinfo.MaxReadBytes)
		if err != nil && !errors.Is(err, errTooLarge) {
			return refuse("%s cannot be read", f.Path)
		}
		src.Files = append(src.Files, composeinfo.FileContent{Path: f.Path, SHA256: f.SHA256, Content: strings.ToValidUTF8(string(b), "\uFFFD"), Truncated: errors.Is(err, errTooLarge)})
	}
	if pr.envErr != "" && src.Env.Exists {
		return refuse("%s", pr.envErr)
	}
	src.Env.Entries = pr.env.View()
	res.Source = src
	return nil
}

func (h *Helper) reveal(pr *project, req composeinfo.Request, res *composeinfo.Result) error {
	if pr.envErr != "" {
		return refuse("%s", pr.envErr)
	}
	v, ok := pr.env.Lookup(req.Key)
	if !ok {
		return refuse("%s is not defined in .env", req.Key)
	}
	res.Value = &v
	return nil
}

// ---- commands ----------------------------------------------------------------

// cmdFor prepares one command: fixed environment, the endpoint's socket, a
// private DOCKER_CONFIG, and for a rootless endpoint the endpoint's user.
func (h *Helper) cmdFor(pr *project, argv []string, timeout time.Duration) (Cmd, func(), error) {
	c := Cmd{Argv: argv, UID: -1, Timeout: timeout}
	uid, gid := 0, 0
	if pr.ep.Mode == dockerinfo.ModeRootless {
		g, err := h.PrimaryGID(pr.ep.UID)
		if err != nil {
			return c, nil, refuse("the rootless endpoint's user has no primary group")
		}
		uid, gid = pr.ep.UID, g
		c.UID, c.GID = uid, gid
	}
	tmpRoot := filepath.Join(h.StateDir, "tmp")
	if err := os.MkdirAll(tmpRoot, 0o711); err != nil {
		return c, nil, err
	}
	tmp, err := os.MkdirTemp(tmpRoot, "run-")
	if err != nil {
		return c, nil, err
	}
	cleanup := func() { _ = os.RemoveAll(tmp) }
	if c.UID >= 0 && h.Chown {
		if err := os.Chown(tmp, uid, gid); err != nil {
			cleanup()
			return c, nil, err
		}
	}
	c.Dir = tmp
	c.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C", "HOME=" + tmp, "DOCKER_CONFIG=" + tmp,
		"DOCKER_HOST=unix://" + pr.ep.Socket, "COMPOSE_ANSI=never", "COMPOSE_PROGRESS=plain"}
	return c, cleanup, nil
}

// Never forward command diagnostics. Compose can interpolate, transform or
// truncate secrets, so replacing literal .env values is insufficient.
func (h *Helper) runCompose(ctx context.Context, pr *project, argv []string, timeout time.Duration) composeinfo.Step {
	step, out := h.runRaw(ctx, pr, argv, timeout)
	if out != "" {
		step.Output = composeinfo.Mask
	}
	return step
}

func (h *Helper) runRaw(ctx context.Context, pr *project, argv []string, timeout time.Duration) (composeinfo.Step, string) {
	step := composeinfo.Step{Argv: argv}
	if !ValidArgv(argv) {
		step.ExitCode = -1
		return step, "refused: the command is outside the reviewed grammar"
	}
	c, cleanup, err := h.cmdFor(pr, argv, timeout)
	if err != nil {
		step.ExitCode = -1
		return step, "the command could not be prepared"
	}
	defer cleanup()
	code, out, err := h.Run(ctx, c)
	if err != nil {
		code = -1
		out = strings.TrimSpace(out + "\nthe command did not complete (" + runErrText(err) + ")")
	}
	step.ExitCode = code
	return step, out
}

func runErrText(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timed out"
	case errors.Is(err, errNoDocker):
		return "the docker CLI is not installed or not root-owned"
	}
	return "start failed"
}

// validate runs docker compose config --quiet, which never prints the
// interpolated model, on the project or on a candidate file set.
func (h *Helper) validate(ctx context.Context, pr *project, files []string, envFile string) composeinfo.Validation {
	st := h.runCompose(ctx, pr, composeArgv(pr.info.Name, pr.dir, files, envFile, verbValidate, ""), configTimeout)
	v := composeinfo.Validation{OK: st.ExitCode == 0, Warnings: []string{}}
	if !v.OK {
		v.Message = "docker compose config exited with status " + strconv.Itoa(st.ExitCode) + " " + st.Output
	}
	return v
}

func (h *Helper) services(ctx context.Context, pr *project) ([]string, error) {
	st, raw := h.runRaw(ctx, pr, composeArgv(pr.info.Name, pr.dir, pr.compose, "", verbServices, ""), configTimeout)
	if st.ExitCode != 0 {
		return nil, refuse("Compose cannot read the project (exit %d)", st.ExitCode)
	}
	out := []string{}
	for _, l := range strings.Split(raw, "\n") {
		if l = strings.TrimSpace(l); composeinfo.ValidService(l) {
			out = append(out, l)
		}
	}
	sort.Strings(out)
	return out, nil
}

// ---- lifecycle and destroy ---------------------------------------------------

var consequences = map[string][]string{
	composeinfo.ActionUp:       {"Creates or updates the project's containers to match its compose files and starts them.", "Images are not built: services with only a build: section fail."},
	composeinfo.ActionDown:     {"Stops and removes the project's containers and networks.", "Volumes are kept. Removing them is a separate, destructive operation."},
	composeinfo.ActionRestart:  {"Restarts the project's containers. They are briefly unavailable."},
	composeinfo.ActionStop:     {"Stops the project's containers. They keep their data and can be started again."},
	composeinfo.ActionStart:    {"Starts the project's existing, stopped containers."},
	composeinfo.ActionPull:     {"Pulls newer images for the project's services. Running containers are not changed until the next up."},
	composeinfo.ActionRecreate: {"Removes and recreates one service's container from its current configuration and image. Other services are not touched."},
}

func (h *Helper) lifecycle(ctx context.Context, pr *project, req composeinfo.Request, res *composeinfo.Result) error {
	if !pr.info.Writable {
		return refuse("%s", pr.info.WriteBlock)
	}
	rv := composeinfo.Review{Kind: req.Kind, Action: req.Action, Service: req.Service, Risk: composeinfo.Risk(req.Kind, req.Action), Commands: [][]string{}, Consequences: []string{}}
	verb := req.Action
	argv := composeArgv(pr.info.Name, pr.dir, pr.compose, "", verb, req.Service)
	rv.Commands = append(rv.Commands, argv)
	if req.Kind == composeinfo.KindDestroy {
		rv.Volumes = append([]string{}, pr.facts.Volumes...)

		for _, c := range pr.facts.Containers {
			rv.AnonymousVolumes = append(rv.AnonymousVolumes, c.AnonVolumes...)
		}
		sort.Strings(rv.AnonymousVolumes)
		anon := len(rv.AnonymousVolumes)
		rv.ConfirmText = pr.info.Name
		rv.Consequences = append(rv.Consequences, "Stops and removes the project's containers and networks.")
		if len(rv.Volumes) > 0 {
			rv.Consequences = append(rv.Consequences, "Deletes these named volumes and all data in them: "+strings.Join(rv.Volumes, ", ")+".")
		} else {
			rv.Consequences = append(rv.Consequences, "The project has no named volumes.")
		}
		if anon > 0 {
			rv.Consequences = append(rv.Consequences, fmt.Sprintf("Also deletes %d anonymous volume(s) attached to its containers.", anon))
		}
		rv.Consequences = append(rv.Consequences, "Bind-mounted host directories are not touched. Deleted volumes cannot be recovered.")
	} else {
		rv.Consequences = append(rv.Consequences, consequences[verb]...)
	}
	if req.Mode == composeinfo.ModeReview {
		v := h.validate(ctx, pr, pr.compose, "")
		rv.Validation = &v
		if !v.OK {
			res.Review = &rv
			return refuse("Compose cannot read the project: %s", v.Message)
		}
		svcs, err := h.services(ctx, pr)
		if err != nil {
			res.Review = &rv
			return err
		}
		pr.info.Services = mergeSorted(pr.info.Services, svcs)
		if req.Action == composeinfo.ActionRecreate && !slices.Contains(svcs, req.Service) {
			return refuse("the project has no service %s", req.Service)
		}
	}
	res.Review = &rv
	digest := composeinfo.Digest(req, pr.info, rv)
	if req.Mode == composeinfo.ModeReview {
		res.Digest = digest
		return nil
	}
	if req.Digest != digest {
		res.Conflict = true
		return refuse("the project changed since it was reviewed (files, owner, adoption or volumes); nothing was run")
	}
	if req.Kind == composeinfo.KindDestroy && req.Confirm != pr.info.Name {
		return refuse("type the project name to confirm that its volumes are deleted; nothing was run")
	}
	timeout := shortTimeout
	switch verb {
	case composeinfo.ActionUp, composeinfo.ActionPull, composeinfo.ActionRecreate:
		timeout = longTimeout
	}
	step := h.runCompose(ctx, pr, argv, timeout)
	run := &composeinfo.Run{Steps: []composeinfo.Step{step}}
	run.Observed = h.observe(ctx, pr)
	res.Run = run
	return nil
}

func mergeSorted(a, b []string) []string {
	m := map[string]bool{}
	for _, x := range append(append([]string{}, a...), b...) {
		m[x] = true
	}
	return sortedKeys(m)
}

// observe reads the project's containers again after a command.
func (h *Helper) observe(ctx context.Context, pr *project) *composeinfo.Observed {
	factsFn := h.Facts
	if factsFn == nil {
		factsFn = h.Probe.ProjectFacts
	}
	f, err := factsFn(ctx, pr.ep, pr.info.Name)
	if err != nil {
		return nil
	}
	o := &composeinfo.Observed{States: map[string]int{}, Volumes: append([]string{}, f.Volumes...)}
	for _, c := range f.Containers {
		o.Containers++
		if c.State == "running" {
			o.Running++
		}
		if dockerinfo.ValidState(c.State) {
			o.States[c.State]++
		}
	}
	return o
}

// ---- adoption ----------------------------------------------------------------

func (h *Helper) adopt(pr *project, req composeinfo.Request, res *composeinfo.Result) error {
	switch {
	case pr.info.Owner == dockerinfo.OwnerHomeControl:
		return refuse("this is HomeControl's own project; it needs no adoption")
	case len(pr.info.Files) == 0:
		return refuse("%s", pr.info.WriteBlock)
	case pr.info.Adoption != nil && pr.info.Adoption.Current:
		return refuse("the project is already adopted and its files have not changed")
	}
	rv := composeinfo.Review{Kind: req.Kind, Action: req.Action, Risk: composeinfo.RiskReversible, Commands: [][]string{}, AdoptFiles: pr.info.Files,
		ReAdoption: pr.info.Adoption != nil}
	rv.Consequences = []string{
		"HomeControl records the project directory and the SHA-256 of these files. It does not move, copy or rewrite them.",
		"From now on HomeControl may run lifecycle actions and edit these files.",
		"If anything else changes these files, HomeControl refuses to change the project until it is adopted again.",
	}
	switch pr.info.Owner {
	case dockerinfo.OwnerGit:
		rv.Consequences = append(rv.Consequences, "The directory is a Git work tree: the next git pull may overwrite HomeControl's edits, and edits are not committed.")
	case dockerinfo.OwnerArcane, dockerinfo.OwnerDockhand, dockerinfo.OwnerKomodo:
		rv.Consequences = append(rv.Consequences, pr.info.Owner+" also manages this project. If it redeploys or edits the files, HomeControl's check fails and it stops changing the project.")
	}
	if rv.ReAdoption {
		rv.Consequences = append(rv.Consequences, "Adopting again accepts the current files as they are now: "+strings.Join(pr.info.Adoption.Changed, ", ")+".")
	}
	res.Review = &rv
	digest := composeinfo.Digest(req, pr.info, rv)
	if req.Mode == composeinfo.ModeReview {
		res.Digest = digest
		return nil
	}
	if req.Digest != digest {
		res.Conflict = true
		return refuse("the project's files changed since the adoption was reviewed; nothing was recorded")
	}
	rec := composeinfo.AdoptionRecord{Endpoint: pr.ep.ID, Project: pr.info.Name, WorkingDir: pr.dir, OwnerAtAdoption: pr.info.Owner,
		Files: composeinfo.RecordFiles(pr.info.Files), AdoptedAt: h.Now().UTC().Truncate(time.Second), AdoptedBy: req.Actor}
	if err := h.updateStore(func(s *composeinfo.AdoptionStore) { s.Put(rec) }); err != nil {
		return refuse("the adoption record could not be written; nothing was recorded")
	}
	res.Run = &composeinfo.Run{Steps: []composeinfo.Step{}, Files: pr.info.Files, Adopted: true}
	return nil
}

// ---- editor ------------------------------------------------------------------

func (h *Helper) edit(ctx context.Context, pr *project, req composeinfo.Request, res *composeinfo.Result) error {
	if !pr.info.Writable {
		return refuse("%s", pr.info.WriteBlock)
	}
	e := req.Edit
	var cur composeinfo.FileInfo
	found := false
	for _, f := range pr.info.Files {
		if f.Path == e.File {
			cur, found = f, true
		}
	}
	if !found {
		return refuse("%s is not one of the project's files", e.File)
	}
	if e.Base != cur.SHA256 {
		res.Conflict = true
		return refuse("%s changed since it was opened; reload it and make the change again", e.File)
	}
	rv := composeinfo.Review{Kind: req.Kind, Action: req.Action, Risk: composeinfo.RiskReversible, Commands: [][]string{}, File: e.File}
	var newText string

	if e.File == composeinfo.EnvFile {
		if pr.envErr != "" {
			return refuse("%s", pr.envErr)
		}
		text, changes, err := pr.env.Apply(e.Set, e.Unset)
		if err != nil {
			return refuse("%s", err.Error())
		}
		if len(text) > composeinfo.MaxEnvBytes {
			return refuse(".env would be larger than 64 KiB")
		}
		newText, rv.EnvChanges = text, changes

		rv.Consequences = []string{"Writes .env with mode 0600 (an existing file keeps its owner). The previous file is kept as a backup readable only by root.",
			"Running containers keep their old values until the project is brought up again."}
	} else {
		old, err := readSmall(pr, e.File, composeinfo.MaxReadBytes)
		if err != nil || composeinfo.Hash(old) != cur.SHA256 {
			res.Conflict = true
			return refuse("%s changed while it was read; reload it", e.File)
		}
		newText = *e.Content
		if newText == string(old) {
			return refuse("the new content is the same as the current file")
		}
		rv.Diff, rv.DiffTruncated = composeinfo.UnifiedDiff(e.File, string(old), newText)
		rv.Consequences = []string{"Replaces " + e.File + " (owner and mode kept). The previous file is kept as a backup readable only by root.",
			"Running containers change only when the project is brought up again."}
	}
	rv.NewSHA256 = composeinfo.Hash([]byte(newText))
	v, err := h.validateCandidate(ctx, pr, e.File, newText)
	if err != nil {
		return err
	}
	rv.Validation = &v
	res.Review = &rv
	if !v.OK {
		return refuse("Compose rejects the new %s: %s", e.File, v.Message)
	}
	digest := composeinfo.Digest(req, pr.info, rv)
	if req.Mode == composeinfo.ModeReview {
		res.Digest = digest
		return nil
	}
	if req.Digest != digest {
		res.Conflict = true
		return refuse("%s or the project changed since the change was reviewed; nothing was written", e.File)
	}
	backup, err := h.backup(pr, e.File)
	if err != nil {
		return refuse("the backup could not be written; nothing was changed")
	}
	if err := h.writeFile(pr, e.File, cur.Exists, newText); err != nil {
		return refuse("%s could not be written (%s); the previous file is unchanged or in the backup %s", e.File, err.Error(), backup)
	}
	files, err := dockerprobe.HashProjectFiles(pr.root, pr.compose)
	run := &composeinfo.Run{Steps: []composeinfo.Step{}, Backup: backup}
	if err == nil {
		run.Files = files
	}
	// HomeControl's own write keeps an adopted project adopted: the record
	// takes the new hashes, and only if every other file still matches.
	if pr.rec != nil && pr.info.Owner != dockerinfo.OwnerHomeControl && err == nil {
		rec := *pr.rec
		rec.Files = composeinfo.RecordFiles(files)
		if uerr := h.updateStore(func(s *composeinfo.AdoptionStore) {
			if cur, ok := s.Find(rec.Endpoint, rec.Project); ok && len(cur.Compare(pr.info.Files)) == 0 {
				s.Put(rec)
			}
		}); uerr == nil {
			run.Adopted = true
		}
	}
	res.Run = run
	return nil
}

// validateCandidate writes the new content next to the file it replaces
// (same directory, so relative paths and includes resolve the same way), runs
// docker compose config --quiet on the candidate set and removes it.
func (h *Helper) validateCandidate(ctx context.Context, pr *project, rel, text string) (composeinfo.Validation, error) {
	name, err := h.candidate(pr, rel, text)
	if err != nil {
		return composeinfo.Validation{}, refuse("the change could not be checked: %s", err.Error())
	}
	defer pr.root.Remove(name)
	files, envFile := pr.compose, ""
	if rel == composeinfo.EnvFile {
		envFile = name
	} else {
		files = slices.Clone(pr.compose)
		for i, f := range files {
			if f == rel {
				files[i] = name
			}
		}
	}
	v := h.validate(ctx, pr, files, envFile)
	v.Message = strings.ReplaceAll(v.Message, pr.dir+"/"+name, pr.dir+"/"+rel)
	if v.OK && rel != composeinfo.EnvFile {
		v.Warnings = h.lsioWarnings(ctx, pr, files)
	}
	return v, nil
}

// lsioWarnings reads the candidate's model without interpolation (so no .env
// value is ever in it) and warns about init or entrypoint on LinuxServer.io
// images, which LinuxServer.io lists as known to be broken.
func (h *Helper) lsioWarnings(ctx context.Context, pr *project, files []string) []string {
	out := []string{}
	st, raw := h.runRaw(ctx, pr, composeArgv(pr.info.Name, pr.dir, files, "", verbModel, ""), configTimeout)
	if st.ExitCode != 0 {
		return out
	}
	var model struct {
		Services map[string]struct {
			Image      string          `json:"image"`
			Init       *bool           `json:"init"`
			Entrypoint json.RawMessage `json:"entrypoint"`
		} `json:"services"`
	}
	if i := strings.IndexByte(raw, '{'); i >= 0 {
		raw = raw[i:]
	}
	if json.Unmarshal([]byte(raw), &model) != nil {
		return out
	}
	names := make([]string, 0, len(model.Services))
	for n := range model.Services {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		s := model.Services[n]
		img := strings.ToLower(s.Image)
		if !strings.HasPrefix(img, "lscr.io/linuxserver/") && !strings.HasPrefix(img, "linuxserver/") && !strings.HasPrefix(img, "ghcr.io/linuxserver/") {
			continue
		}
		if s.Init != nil && *s.Init {
			out = append(out, n+": init is set on a LinuxServer.io image; LinuxServer.io lists a custom init as known to be broken.")
		}
		if len(s.Entrypoint) > 0 && string(s.Entrypoint) != "null" {
			out = append(out, n+": entrypoint is overridden on a LinuxServer.io image; LinuxServer.io lists this as known to be broken.")
		}
	}
	return out
}
