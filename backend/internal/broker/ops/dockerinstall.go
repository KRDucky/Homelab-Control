// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package ops

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"homelab-control/backend/internal/aptapply"
	"homelab-control/backend/internal/broker/proto"
	"homelab-control/backend/internal/broker/runner"
	. "homelab-control/backend/internal/broker/types"
	"homelab-control/backend/internal/broker/writes"
	"homelab-control/backend/internal/dockerinstall"
	"homelab-control/backend/internal/safefile"
)

// M12-2a (owner 2026-12-18, ADR 0017 item 9, ADR 0014/0015 first authorized
// use, ADR 0008 Amendment 23): install Docker Engine and Compose from Docker's
// apt repository, or the distribution's packages as the fallback.
//
//   - docker.install.status reads os-release, the shipped key, the APT source
//     files, dpkg's status file and `apt-cache policy`. It changes nothing.
//   - docker.install.source.plan/apply: write Docker's pinned keyring and one
//     deb822 docker.sources through hc-apt-apply (only when absent; a matching
//     source is reused, a mismatching one stops the plan), then refresh the
//     package lists with the closed docker-apt.update template. With source
//     "distro" it only refreshes.
//   - docker.install.packages.plan/apply: APT's own simulation of the exact
//     install, bound to candidate versions and origins; apply re-simulates,
//     compares, and runs docker-apt.install with name=version targets.
//
// Every apply needs the plan token and a password re-entry (disruptive), and
// is journaled before anything runs. No rollback is claimed.

const (
	dockerInstallLock        = "docker-install"
	dockerSourceApplyOp      = "docker.install.source.apply"
	dockerPackagesApplyOp    = "docker.install.packages.apply"
	dockerSourceTarget       = "docker-apt-source"
	dockerPackagesTarget     = "docker-packages"
	dockerAptHelperDisabled  = "The APT settings helper (hc-apt-apply) is not enabled, so Docker's key and source cannot be written. An administrator enables it with: systemctl enable --now homelab-control-apt-apply.socket"
	dockerInstallUpdateLimit = 11 * time.Minute
	dockerInstallLimit       = 26 * time.Minute
)

func badDocker(msg string) error { return &proto.Error{Code: proto.CodeBadRequest, Message: msg} }

func conflictDocker(msg string) error { return &proto.Error{Code: proto.CodeConflict, Message: msg} }

// dockerHost is everything the status, plans and applies read from the host.
type dockerHost struct {
	distro    dockerinstall.Distro
	osRelease bool
	keyBytes  []byte
	key       dockerinstall.KeyCheck
	source    dockerinstall.SourceReport
	sourceDig string // digest of every Docker source file and the keyring as read
	installed map[string]string
	helper    bool
}

func (env *Env) dockerArch() string {
	if env.DockerArch != "" {
		return env.DockerArch
	}
	return dockerinstall.DebArch(runtime.GOARCH)
}

// readDockerHost gathers the host state. Unreadable pieces are reported in
// the state, never guessed.
func readDockerHost(env *Env) (dockerHost, error) {
	var h dockerHost
	b, err := os.ReadFile(env.Roots.Path(aptapply.OSRelease))
	if err == nil && len(b) < 64<<10 {
		h.distro = dockerinstall.ParseOSRelease(string(b))
		h.osRelease = true
	}
	h.distro.Arch = env.dockerArch()

	h.key = dockerinstall.KeyCheck{Path: dockerinstall.ShippedKeyPath, Fingerprint: dockerinstall.FormatFingerprint(dockerinstall.PinnedFingerprint)}
	kb, err := safefile.Read(env.Roots.Path(dockerinstall.ShippedKeyPath), dockerinstall.MaxKeyBytes)
	switch {
	case err != nil:
		h.key.Error = "The Docker key the package ships (" + dockerinstall.ShippedKeyPath + ") cannot be read."
	default:
		if cerr := dockerinstall.CheckShippedKey(kb); cerr != nil {
			h.key.Error = cerr.Error() + ". Reinstall the homelab-control package; nothing is written with this key."
		} else {
			h.key.OK, h.keyBytes = true, kb
		}
	}

	var files []dockerinstall.FoundFile
	dig := []string{}
	add := func(abs string, own bool) {
		t, err := safefile.Read(env.Roots.Path(abs), aptapply.MaxFileBytes)
		if err != nil {
			if !os.IsNotExist(err) && own {
				files = append(files, dockerinstall.FoundFile{Path: abs, Text: "unreadable download.docker.com"})
				dig = append(dig, abs+"=unreadable")
			}
			return
		}
		if own || dockerinstall.MentionsDocker(string(t)) {
			files = append(files, dockerinstall.FoundFile{Path: abs, Text: string(t)})
			dig = append(dig, abs+"="+aptapply.Digest(t))
		}
	}
	add("/etc/apt/sources.list", false)
	ents, _ := os.ReadDir(env.Roots.Path("/etc/apt/sources.list.d"))
	for _, e := range ents {
		n := e.Name()
		if !strings.HasSuffix(n, ".list") && !strings.HasSuffix(n, ".sources") {
			continue
		}
		p := "/etc/apt/sources.list.d/" + n
		add(p, p == dockerinstall.SourcesPath || p == dockerinstall.ListPath)
	}
	keyring := dockerinstall.KeyringAbsent
	if kr, err := safefile.Read(env.Roots.Path(dockerinstall.KeyringPath), dockerinstall.MaxKeyBytes); err == nil {
		keyring = dockerinstall.KeyringOther
		if keys, perr := dockerinstall.ParseKeys(kr); perr == nil && dockerinstall.KeyMatches(keys) {
			keyring = dockerinstall.KeyringMatching
		}
		dig = append(dig, dockerinstall.KeyringPath+"="+aptapply.Digest(kr))
	} else if !os.IsNotExist(err) {
		keyring = dockerinstall.KeyringOther
		dig = append(dig, dockerinstall.KeyringPath+"=unreadable")
	}
	h.source = dockerinstall.Classify(h.distro, files, func(p string) []dockerinstall.Key { return readKeyring(env, p) }, keyring)
	sort.Strings(dig)
	h.sourceDig = dockerinstall.Digest(dig...)

	h.installed = map[string]string{}
	if f, err := os.Open(env.Roots.Path("/var/lib/dpkg/status")); err == nil {
		h.installed, err = dockerinstall.ReadDpkgStatus(f, dockerinstall.AllPackageNames())
		f.Close()
		if err != nil {
			return h, &proto.Error{Code: proto.CodeUnavailable, Message: "dpkg's status file cannot be read"}
		}
	} else {
		return h, &proto.Error{Code: proto.CodeUnavailable, Message: "dpkg's status file cannot be read"}
	}
	if fi, err := os.Stat(env.Roots.Path(aptApplySock)); err == nil && fi.Mode()&os.ModeSocket != 0 {
		h.helper = true
	}
	return h, nil
}

// keyringDirs are where a Signed-By keyring may live to count as a match.
var keyringDirs = []string{"/etc/apt/keyrings/", "/usr/share/keyrings/", "/etc/apt/trusted.gpg.d/"}

func readKeyring(env *Env, p string) []dockerinstall.Key {
	clean := path.Clean(p)
	ok := false
	for _, d := range keyringDirs {
		if strings.HasPrefix(clean, d) && !strings.Contains(clean[len(d):], "/") {
			ok = true
		}
	}
	if !ok {
		return nil
	}
	b, err := safefile.Read(env.Roots.Path(clean), dockerinstall.MaxKeyBytes)
	if err != nil {
		return nil
	}
	keys, err := dockerinstall.ParseKeys(b)
	if err != nil {
		return nil
	}
	return keys
}

func (h dockerHost) engine() string {
	switch {
	case h.installed["docker-ce"] != "":
		return "docker-ce"
	case h.installed["docker.io"] != "":
		return "docker.io"
	}
	return "none"
}

func (h dockerHost) compose() string {
	for _, p := range []string{"docker-compose-plugin", "docker-compose-v2"} {
		if h.installed[p] != "" {
			return p
		}
	}
	// Debian 13's docker-compose is Compose v2 (2.x); older ones are v1.
	if v := h.installed["docker-compose"]; v != "" && dockerinstall.CompareVersions(v, "2") >= 0 {
		return "docker-compose"
	}
	return "none"
}

// dockerPolicy runs `apt-cache policy -- names` as the service user.
func (env *Env) dockerPolicy(ctx context.Context, names []string) (map[string]dockerinstall.Candidate, error) {
	if env.DockerAptPolicy != nil {
		out, err := env.DockerAptPolicy(ctx, names)
		if err != nil {
			return nil, err
		}
		return dockerinstall.ParsePolicy(out), nil
	}
	if env.Runner == nil || !env.Runner.Available("apt-cache") {
		return nil, errors.New("apt-cache is not installed")
	}
	res, err := env.Runner.Run(ctx, "apt-cache", append([]string{"policy", "--"}, names...)...)
	if err != nil || res.ExitCode != 0 {
		return nil, errors.New("apt-cache policy failed")
	}
	return dockerinstall.ParsePolicy(string(res.Stdout)), nil
}

// dockerSimulate runs the unprivileged simulation of an install.
func (env *Env) dockerSimulate(ctx context.Context, targets []string) ([]dockerinstall.Change, error) {
	var out string
	if env.DockerAptSimulate != nil {
		s, err := env.DockerAptSimulate(ctx, targets)
		if err != nil {
			return nil, err
		}
		out = s
	} else {
		if env.Runner == nil {
			return nil, errors.New("apt-get is not available")
		}
		res, err := env.Runner.RunDockerAptSimulation(ctx, targets)
		if err != nil {
			return nil, errors.New("the APT simulation could not be run")
		}
		if res.ExitCode != 0 {
			return nil, errors.New("APT cannot install these packages: " + clean(lastLine(res.Stderr), 240))
		}
		out = string(res.Stdout)
	}
	cs, ok := dockerinstall.ParseSimulation(out)
	if !ok {
		return nil, errors.New("APT's simulation printed a line HomeControl cannot read")
	}
	return cs, nil
}

func lastLine(s string) string {
	ls := strings.Split(strings.TrimSpace(s), "\n")
	return ls[len(ls)-1]
}

// dockerRoot runs one of the two Docker APT root templates.
func (env *Env) dockerRoot(ctx context.Context, t runner.RootTemplate, targets ...string) (runner.Result, error) {
	if env.DockerAptRoot != nil {
		return env.DockerAptRoot(ctx, t, targets)
	}
	if env.RootExec == nil {
		return runner.Result{}, errors.New("root-exec handle missing")
	}
	return env.RootExec.Run(ctx, t, targets...)
}

func dockerInstallStatus(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
	if err := requireNoArgs(raw); err != nil {
		return nil, err
	}
	h, err := readDockerHost(env)
	if err != nil {
		return nil, err
	}
	st := dockerinstall.Status{Distro: h.distro, Supported: h.distro.Supported(), DockerSuite: h.distro.HasDockerSuite(),
		SuitesVerified: dockerinstall.SuitesVerified, ShippedKey: h.key, Source: h.source, Engine: h.engine(), Compose: h.compose(),
		Installed: []dockerinstall.Installed{}, Candidates: []dockerinstall.Candidate{}, Alternatives: []string{}, Helper: "disabled"}
	if h.helper {
		st.Helper = "available"
	}
	for _, n := range dockerinstall.AllPackageNames() {
		if v := h.installed[n]; v != "" {
			st.Installed = append(st.Installed, dockerinstall.Installed{Package: n, Version: v})
		}
	}
	if !st.Supported {
		st.Reason = "Installing Docker is supported on Debian and Ubuntu only (os-release ID debian or ubuntu with a codename)."
		st.Next = dockerinstall.NextBlocked
		return st, nil
	}
	names := append(slices.Clone(dockerinstall.DockerPackages), dockerinstall.DistroPackages(h.distro.ID)...)
	pctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	cands, perr := env.dockerPolicy(pctx, names)
	cancel()
	if perr != nil {
		st.CandidatesNote = "apt-cache policy could not be read, so candidate versions are not shown."
	}
	for _, n := range names {
		if c, ok := cands[n]; ok {
			st.Candidates = append(st.Candidates, c)
		}
	}
	dockerReady := h.key.OK && st.DockerSuite
	fromDocker := dockerReady && cands["docker-ce"].FromDockerRepo(h.distro)
	distroCand := cands["docker.io"].Candidate != "" && cands["docker.io"].OnlyOffDocker()
	switch {
	case !st.DockerSuite:
		st.Notes = append(st.Notes, "Docker's repository has no verified suite for "+h.distro.ID+" "+h.distro.Codename+" ("+h.distro.Arch+", checked "+dockerinstall.SuitesVerified+"); the distribution's packages are the fallback.")
	case !h.key.OK:
		st.Notes = append(st.Notes, h.key.Error)
	}
	if h.source.State == dockerinstall.SourceMismatch {
		st.Notes = append(st.Notes, "An existing Docker source does not match Docker's repository and pinned key. HomeControl shows it and does not change it; fix or remove it by hand to use Docker's packages.")
	}
	if h.source.State == dockerinstall.SourceAbsent && h.source.Keyring == dockerinstall.KeyringOther {
		st.Notes = append(st.Notes, dockerinstall.KeyringPath+" exists with a key other than Docker's pinned key; it is not overwritten.")
	}
	canDockerSource := dockerReady && h.source.State != dockerinstall.SourceMismatch &&
		!(h.source.State == dockerinstall.SourceAbsent && h.source.Keyring == dockerinstall.KeyringOther)
	installed := st.Engine != "none" && st.Compose != "none"
	switch {
	case st.Engine == "docker-ce" && installed:
		st.Next = dockerinstall.NextNone
	case st.Engine == "docker-ce":
		st.Next = dockerinstall.NextInstallDocker // the Compose plugin is missing
		if !fromDocker {
			st.Next = dockerinstall.NextSourceDocker
		}
	case st.Engine == "docker.io":
		st.Next = dockerinstall.NextNone
		if !installed {
			st.Next = dockerinstall.NextInstallDistro
		}
		if canDockerSource {
			st.Alternatives = append(st.Alternatives, dockerinstall.NextSwitchDocker)
		}
	case canDockerSource && fromDocker:
		st.Next = dockerinstall.NextInstallDocker
		st.Alternatives = append(st.Alternatives, dockerinstall.NextInstallDistro)
	case canDockerSource:
		st.Next = dockerinstall.NextSourceDocker
		st.Alternatives = append(st.Alternatives, dockerinstall.NextInstallDistro)
	default:
		st.Next = dockerinstall.NextInstallDistro
	}
	if st.Next == dockerinstall.NextInstallDistro && !distroCand {
		st.Notes = append(st.Notes, "The package lists have no docker.io candidate yet; refresh them (source \"distro\") first.")
	}
	return st, nil
}

type dockerSourceArgs struct {
	Source string `json:"source"`
	Token  string `json:"token,omitempty"`
}

func decodeDockerSource(raw json.RawMessage) (dockerSourceArgs, error) {
	var a dockerSourceArgs
	if err := proto.DecodeArgs(raw, &a); err != nil || (a.Source != dockerinstall.SourceDocker && a.Source != dockerinstall.SourceDistro) {
		return a, badDocker("arguments must be {\"source\": \"docker\" | \"distro\"}")
	}
	return a, nil
}

func dockerSourceAuditArgs(raw json.RawMessage) string {
	a, err := decodeDockerSource(raw)
	if err != nil {
		return "invalid args"
	}
	return "source=" + a.Source
}

func requireDockerWrite(env *Env) error {
	if env.Actor.User == "" || env.Actor.Session == "" {
		return &proto.Error{Code: proto.CodeForbidden, Message: "write operations must be requested from an authenticated session"}
	}
	if env.Writes == nil {
		return &proto.Error{Code: proto.CodeUnavailable, Message: "the operation journal is not available, so the change cannot be reviewed"}
	}
	if env.Writes.Locked(dockerInstallLock) {
		return &proto.Error{Code: proto.CodeBusy, Message: "another Docker install step is in progress"}
	}
	return nil
}

// dockerSourceReview checks the source step and returns the files it would
// write and the state digest the token binds.
func dockerSourceReview(env *Env, h dockerHost, source string) ([]dockerinstall.PlannedFile, bool, string, error) {
	if !h.distro.Supported() {
		return nil, false, "", &proto.Error{Code: proto.CodeUnavailable, Message: "Installing Docker is supported on Debian and Ubuntu only"}
	}
	state := dockerinstall.Digest(source, h.distro.ID, h.distro.Codename, h.distro.Arch, h.source.State, h.source.Keyring, h.sourceDig)
	if source == dockerinstall.SourceDistro {
		return []dockerinstall.PlannedFile{}, false, state, nil
	}
	if !h.key.OK {
		return nil, false, "", conflictDocker(h.key.Error)
	}
	if !h.distro.HasDockerSuite() {
		return nil, false, "", conflictDocker("Docker's repository has no verified suite for " + h.distro.ID + " " + h.distro.Codename + " (" + h.distro.Arch + "); use the distribution's packages (source \"distro\")")
	}
	switch h.source.State {
	case dockerinstall.SourceMismatch:
		return nil, false, "", conflictDocker("An existing Docker source does not match Docker's repository and pinned key; it is not changed. " + strings.Join(h.source.Reasons, " "))
	case dockerinstall.SourceMatching:
		return []dockerinstall.PlannedFile{{Path: h.source.File, Action: "reuse"}}, false, state, nil
	}
	if h.source.Keyring == dockerinstall.KeyringOther {
		return nil, false, "", conflictDocker(dockerinstall.KeyringPath + " exists with a key other than Docker's pinned key; it is not overwritten")
	}
	files := []dockerinstall.PlannedFile{}
	if h.source.Keyring == dockerinstall.KeyringMatching {
		files = append(files, dockerinstall.PlannedFile{Path: dockerinstall.KeyringPath, Action: "reuse", Mode: "0644"})
	} else {
		files = append(files, dockerinstall.PlannedFile{Path: dockerinstall.KeyringPath, Action: "create", Mode: "0644",
			Content: "Docker's key " + dockerinstall.FormatFingerprint(dockerinstall.PinnedFingerprint) + " (copied from " + dockerinstall.ShippedKeyPath + ", SHA-256 " + dockerinstall.PinnedKeySHA256 + ")"})
	}
	files = append(files, dockerinstall.PlannedFile{Path: dockerinstall.SourcesPath, Action: "create", Mode: "0644", Content: dockerinstall.RenderSources(h.distro)})
	return files, true, state, nil
}

func dockerSourcePlan(_ context.Context, env *Env, raw json.RawMessage) (any, error) {
	a, err := decodeDockerSource(raw)
	if err != nil {
		return nil, err
	}
	if a.Token != "" {
		return nil, badDocker("a plan request takes no token")
	}
	if err := requireDockerWrite(env); err != nil {
		return nil, err
	}
	h, err := readDockerHost(env)
	if err != nil {
		return nil, err
	}
	files, writesFiles, state, err := dockerSourceReview(env, h, a.Source)
	if err != nil {
		return nil, err
	}
	if writesFiles && !h.helper {
		return nil, &proto.Error{Code: proto.CodeUnavailable, Message: dockerAptHelperDisabled}
	}
	tok, b, err := env.Writes.Mint(writes.Binding{Op: dockerSourceApplyOp, Action: a.Source, Target: dockerSourceTarget,
		Actor: env.Actor.User, Session: env.Actor.Session, StateDigest: state, Risk: RiskDisruptive})
	if err != nil {
		return nil, &proto.Error{Code: proto.CodeInternal, Message: "could not issue a plan token"}
	}
	p := dockerinstall.SourcePlan{Source: a.Source, Distro: h.distro, Files: files, Refresh: "apt-get update (as " + dockerinstall.LogUnit + ")",
		Risk: RiskDisruptive, StepUpRequired: true, ConfirmationRequired: true, Token: tok, ExpiresAt: b.Expires}
	refresh := "Refresh the package lists of every configured source (apt-get update). This downloads index files from the network; APT checks their signatures as usual."
	if a.Source == dockerinstall.SourceDocker {
		p.Fingerprint = dockerinstall.FormatFingerprint(dockerinstall.PinnedFingerprint)
		if writesFiles {
			p.Effect = "Add Docker's apt repository (" + h.distro.RepoURI() + ", suite " + h.distro.Codename + ", component stable), trusted only with Docker's key " + p.Fingerprint + ", then refresh the package lists."
		} else {
			p.Effect = "Reuse the existing Docker source " + h.source.File + " unchanged, then refresh the package lists."
		}
		p.Consequences = []string{refresh,
			"Docker's repository becomes a trusted package source for this host, for the packages it publishes. Its key is limited to this source (Signed-By), not trusted globally.",
			"Packages from Docker run their own maintainer scripts as root when installed; a signature proves who published them, not that they are safe.",
			"Nothing is installed in this step. The files are not removed automatically later; delete them by hand to remove the source."}
	} else {
		p.Effect = "Refresh the package lists so the distribution's Docker packages can be planned."
		p.Consequences = []string{refresh, "No source file is written and nothing is installed in this step."}
	}
	return p, nil
}

func dockerSourceApply(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
	a, err := decodeDockerSource(raw)
	if err != nil {
		return nil, err
	}
	if a.Token == "" {
		return nil, badDocker("the plan token is missing")
	}
	b, unlock, err := consumeDocker(env, a.Token, dockerSourceApplyOp, a.Source, dockerSourceTarget)
	if err != nil {
		return nil, err
	}
	defer unlock()
	h, err := readDockerHost(env)
	if err != nil {
		return nil, err
	}
	_, writesFiles, state, err := dockerSourceReview(env, h, a.Source)
	if err != nil {
		return nil, err
	}
	if state != b.StateDigest {
		return nil, conflictDocker("the APT source files, the keyring or the release changed since the plan was made; nothing was changed. Review it again.")
	}
	rec, opID, err := dockerIntent(env, b, dockerSourceApplyOp, a.Source, dockerSourceTarget)
	if err != nil {
		return nil, err
	}
	out := dockerinstall.Outcome{OperationID: opID, Action: a.Source, Steps: []dockerinstall.Step{}, Log: "journalctl -u " + dockerinstall.LogUnit}
	if writesFiles {
		cctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		res, cerr := env.callAptApply(cctx, aptapply.Request{Version: aptapply.ProtocolVersion, Action: aptapply.ActionDockerSource})
		cancel()
		switch {
		case cerr != nil:
			out.Steps = append(out.Steps, dockerinstall.Step{Step: "write key and source", Detail: "the helper did not answer"})
			return dockerFinish(env, rec, out, OutcomeUncertain, dockerAptHelperDisabled+" If it started, check "+dockerinstall.SourcesPath+" and "+dockerinstall.KeyringPath+" before trying again.")
		case !res.OK:
			out.Steps = append(out.Steps, dockerinstall.Step{Step: "write key and source", Detail: safeSummary(res.Message)})
			return dockerFinish(env, rec, out, OutcomeFailed, "Nothing was installed. "+safeSummary(res.Message))
		}
		out.Steps = append(out.Steps, dockerinstall.Step{Step: "write key and source", OK: true, Detail: safeSummary(res.Message)})
		// Read back what the helper wrote; the classification must now match.
		if h2, err := readDockerHost(env); err != nil || h2.source.State != dockerinstall.SourceMatching {
			out.Steps = append(out.Steps, dockerinstall.Step{Step: "read back source", Detail: "the source does not read back as Docker's repository with the pinned key"})
			return dockerFinish(env, rec, out, OutcomeFailed, "The written source does not read back as planned; the package lists were not refreshed. Check "+dockerinstall.SourcesPath+".")
		}
		out.Steps = append(out.Steps, dockerinstall.Step{Step: "read back source", OK: true})
	} else if a.Source == dockerinstall.SourceDocker {
		out.Steps = append(out.Steps, dockerinstall.Step{Step: "reuse source", OK: true, Detail: h.source.File + " is reused unchanged"})
	}
	uctx, cancel := context.WithTimeout(ctx, dockerInstallUpdateLimit)
	res, rerr := env.dockerRoot(uctx, runner.RootDockerAptUpdate)
	cancel()
	switch {
	case rerr != nil && errors.Is(rerr, runner.ErrTimeout):
		out.Steps = append(out.Steps, dockerinstall.Step{Step: "refresh package lists", Detail: "no answer in time"})
		return dockerFinish(env, rec, out, OutcomeUncertain, "The package list refresh did not finish in time; it may still be running. See "+out.Log+".")
	case rerr != nil:
		out.Steps = append(out.Steps, dockerinstall.Step{Step: "refresh package lists", Detail: "could not be started"})
		return dockerFinish(env, rec, out, OutcomeFailed, "The package lists could not be refreshed (apt-get update could not be started). Another APT run may be active; see "+out.Log+".")
	case res.ExitCode != 0:
		out.Steps = append(out.Steps, dockerinstall.Step{Step: "refresh package lists", Detail: "apt-get update failed"})
		return dockerFinish(env, rec, out, OutcomeFailed, "apt-get update failed (for example a network or signature error); see "+out.Log+". The source files stay as written.")
	}
	out.Steps = append(out.Steps, dockerinstall.Step{Step: "refresh package lists", OK: true})
	h2, _ := readDockerHost(env)
	names := dockerinstall.Packages(a.Source, h.distro.ID)
	pctx, pcancel := context.WithTimeout(ctx, 20*time.Second)
	cands, perr := env.dockerPolicy(pctx, names)
	pcancel()
	first := names[0]
	c := cands[first]
	switch {
	case perr != nil:
		out.Steps = append(out.Steps, dockerinstall.Step{Step: "candidate " + first, Detail: "apt-cache policy could not be read"})
		return dockerFinish(env, rec, out, OutcomeUncertain, "The package lists were refreshed, but the candidate could not be read back.")
	case a.Source == dockerinstall.SourceDocker && !c.FromDockerRepo(h2.distro):
		out.Steps = append(out.Steps, dockerinstall.Step{Step: "candidate " + first, Detail: "not offered by Docker's repository"})
		return dockerFinish(env, rec, out, OutcomeFailed, "After the refresh, "+first+" is not offered by Docker's repository. See "+out.Log+".")
	case c.Candidate == "":
		out.Steps = append(out.Steps, dockerinstall.Step{Step: "candidate " + first, Detail: "no candidate"})
		return dockerFinish(env, rec, out, OutcomeFailed, "After the refresh, APT has no candidate for "+first+".")
	}
	out.Steps = append(out.Steps, dockerinstall.Step{Step: "candidate " + first, OK: true, Detail: c.Candidate + " from " + strings.Join(c.Sources, ", ")})
	return dockerFinish(env, rec, out, OutcomeSucceeded, "The package lists are ready; plan the package install next.")
}

// consumeDocker verifies and uses a plan token, then takes the install lock.
func consumeDocker(env *Env, token, op, action, target string) (writes.Binding, func(), error) {
	if env.Actor.User == "" || env.Actor.Session == "" {
		return writes.Binding{}, nil, &proto.Error{Code: proto.CodeForbidden, Message: "write operations must be requested from an authenticated session"}
	}
	if env.Writes == nil {
		return writes.Binding{}, nil, &proto.Error{Code: proto.CodeUnavailable, Message: "the operation journal is not available, so nothing was changed"}
	}
	b, err := env.Writes.Consume(token, writes.Request{Op: op, Action: action, Target: target, Actor: env.Actor.User,
		Session: env.Actor.Session, StepUpAt: env.Actor.StepUpAt})
	switch {
	case errors.Is(err, writes.ErrStepUp):
		return b, nil, &proto.Error{Code: proto.CodeStepUpRequired, Message: "re-enter your password to confirm this change"}
	case err != nil:
		return b, nil, &proto.Error{Code: proto.CodeInvalidToken, Message: "the plan is invalid, expired or already used; review the change again"}
	}
	unlock, err := env.Writes.Lock(dockerInstallLock)
	if err != nil {
		return b, nil, &proto.Error{Code: proto.CodeBusy, Message: "another Docker install step is in progress"}
	}
	return b, unlock, nil
}

func dockerIntent(env *Env, b writes.Binding, op, action, target string) (writes.Record, string, error) {
	rec := writes.Record{Op: op, Action: action, Target: target, Actor: env.Actor.User,
		RequestID: env.Actor.RequestID, TokenID: b.ID, Risk: b.Risk, State: b.StateDigest}
	opID, err := env.Writes.Intent(rec)
	if err != nil {
		return rec, "", &proto.Error{Code: proto.CodeUnavailable, Message: "the operation journal cannot be written; nothing was changed"}
	}
	rec.OpID = opID
	return rec, opID, nil
}

func dockerFinish(env *Env, rec writes.Record, out dockerinstall.Outcome, outcome, msg string) (any, error) {
	out.Outcome, out.Message = outcome, msg
	rec.Outcome, rec.Message = outcome, msg
	if err := env.Writes.Outcome(rec); err != nil {
		out.Message += " The outcome could not be written to the operation journal."
	}
	return out, nil
}

type dockerPackagesArgs struct {
	Source  string   `json:"source"`
	Targets []string `json:"targets,omitempty"`
	Token   string   `json:"token,omitempty"`
	Confirm string   `json:"confirm,omitempty"`
}

func decodeDockerPackages(raw json.RawMessage) (dockerPackagesArgs, error) {
	var a dockerPackagesArgs
	if err := proto.DecodeArgs(raw, &a); err != nil || (a.Source != dockerinstall.SourceDocker && a.Source != dockerinstall.SourceDistro) {
		return a, badDocker("arguments must be {\"source\": \"docker\" | \"distro\"} (apply adds targets, token and confirm)")
	}
	if len(a.Targets) > 8 || len(a.Confirm) > 64 {
		return a, badDocker("too many targets or too long a confirmation")
	}
	for _, t := range a.Targets {
		if !dockerinstall.ValidTarget(t) {
			return a, badDocker("targets must be name=version of the reviewed Docker packages")
		}
	}
	return a, nil
}

func dockerPackagesAuditArgs(raw json.RawMessage) string {
	a, err := decodeDockerPackages(raw)
	if err != nil {
		return "invalid args"
	}
	return "source=" + a.Source + " targets=" + clean(strings.Join(a.Targets, ","), 600)
}

// dockerPackagesReview simulates the install of targets and checks every
// rule: origins, allowed removals, no downgrade. It returns the changes, the
// removals and the state digest.
func dockerPackagesReview(ctx context.Context, env *Env, h dockerHost, source string, targets []string) ([]dockerinstall.Change, []dockerinstall.Change, string, error) {
	cs, err := env.dockerSimulate(ctx, targets)
	if err != nil {
		return nil, nil, "", &proto.Error{Code: proto.CodeUnavailable, Message: err.Error()}
	}
	var changes, removals []dockerinstall.Change
	var instNames []string
	for _, c := range cs {
		switch c.Action {
		case "remove":
			if source == dockerinstall.SourceDistro || !slices.Contains(dockerinstall.ConflictPackages, c.Package) {
				return nil, nil, "", conflictDocker("APT would remove " + c.Package + ", which is not one of the distribution's Docker packages Docker's packages replace. HomeControl does not remove other packages; nothing was planned.")
			}
			removals = append(removals, c)
		case "downgrade":
			return nil, nil, "", conflictDocker("APT would downgrade " + c.Package + "; HomeControl does not downgrade packages.")
		default:
			changes = append(changes, c)
			instNames = append(instNames, c.Package)
		}
	}
	if len(changes) == 0 {
		return nil, nil, "", conflictDocker("these packages are already installed at their candidate versions; nothing would change")
	}
	if len(instNames) > 48 {
		return nil, nil, "", conflictDocker("APT would install more packages than HomeControl reviews for Docker; nothing was planned")
	}
	pctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	cands, err := env.dockerPolicy(pctx, instNames)
	cancel()
	if err != nil {
		return nil, nil, "", &proto.Error{Code: proto.CodeUnavailable, Message: "the candidates' origins (apt-cache policy) could not be read"}
	}
	named := dockerinstall.Packages(source, h.distro.ID)
	for i, c := range changes {
		cand := cands[c.Package]
		if cand.Candidate != c.Version {
			return nil, nil, "", conflictDocker("APT's candidate for " + c.Package + " is not the version the simulation installs; refresh and plan again")
		}
		changes[i].Release = strings.Join(cand.Sources, ", ")
		if !slices.Contains(named, c.Package) {
			continue
		}
		if source == dockerinstall.SourceDocker && !cand.FromDockerRepo(h.distro) {
			return nil, nil, "", conflictDocker(c.Package + " " + c.Version + " is not offered by Docker's repository " + h.distro.RepoURI() + " " + h.distro.Codename + "/stable")
		}
		if source == dockerinstall.SourceDistro && !cand.OnlyOffDocker() {
			return nil, nil, "", conflictDocker(c.Package + " " + c.Version + " would come from Docker's repository, not the distribution")
		}
	}
	inst := []string{}
	for _, n := range dockerinstall.AllPackageNames() {
		inst = append(inst, n+"="+h.installed[n])
	}
	state := dockerinstall.Digest(append([]string{source, h.distro.ID, h.distro.Codename, h.distro.Arch, h.sourceDig,
		dockerinstall.ChangesDigest(cs), strings.Join(targets, " ")}, inst...)...)
	return changes, removals, state, nil
}

// dockerPackagesGate checks the source rules shared by plan and apply.
func dockerPackagesGate(h dockerHost, source string) error {
	if !h.distro.Supported() {
		return &proto.Error{Code: proto.CodeUnavailable, Message: "Installing Docker is supported on Debian and Ubuntu only"}
	}
	if source == dockerinstall.SourceDistro {
		if h.installed["docker-ce"] != "" {
			return conflictDocker("Docker's docker-ce is installed; HomeControl does not replace it with the distribution's packages")
		}
		return nil
	}
	switch {
	case !h.key.OK:
		return conflictDocker(h.key.Error)
	case !h.distro.HasDockerSuite():
		return conflictDocker("Docker's repository has no verified suite for this release; use the distribution's packages")
	case h.source.State != dockerinstall.SourceMatching:
		return conflictDocker("Docker's repository is not configured with the pinned key yet; add the source first (docker.install.source)")
	}
	return nil
}

func dockerPackagesPlan(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
	a, err := decodeDockerPackages(raw)
	if err != nil {
		return nil, err
	}
	if a.Token != "" || a.Confirm != "" || len(a.Targets) > 0 {
		return nil, badDocker("a plan request takes only the source")
	}
	if err := requireDockerWrite(env); err != nil {
		return nil, err
	}
	h, err := readDockerHost(env)
	if err != nil {
		return nil, err
	}
	if err := dockerPackagesGate(h, a.Source); err != nil {
		return nil, err
	}
	named := dockerinstall.Packages(a.Source, h.distro.ID)
	// First pass: which named packages would change, at which versions.
	first, err := env.dockerSimulate(ctx, named)
	if err != nil {
		return nil, &proto.Error{Code: proto.CodeUnavailable, Message: err.Error()}
	}
	var targets []string
	for _, c := range first {
		if c.Action != "remove" && slices.Contains(named, c.Package) {
			targets = append(targets, c.Package+"="+c.Version)
		}
	}
	if len(targets) == 0 {
		return nil, conflictDocker("these packages are already installed at their candidate versions; nothing would change")
	}
	sort.Strings(targets)
	changes, removals, state, err := dockerPackagesReview(ctx, env, h, a.Source, targets)
	if err != nil {
		return nil, err
	}
	tok, b, err := env.Writes.Mint(writes.Binding{Op: dockerPackagesApplyOp, Action: a.Source, Target: dockerPackagesTarget,
		Actor: env.Actor.User, Session: env.Actor.Session, StateDigest: state, Risk: RiskDisruptive})
	if err != nil {
		return nil, &proto.Error{Code: proto.CodeInternal, Message: "could not issue a plan token"}
	}
	p := dockerinstall.PackagesPlan{Source: a.Source, Distro: h.distro, Targets: targets, Changes: changes, Removals: removals,
		Command: strings.Join(append([]string{"systemd-run"}, append(runner.DockerAptInstallPrefix(), targets...)...), " "),
		Risk:    RiskDisruptive, StepUpRequired: true, ConfirmationRequired: true, Token: tok, ExpiresAt: b.Expires}
	if p.Removals == nil {
		p.Removals = []dockerinstall.Change{}
	}
	from := "Docker's apt repository"
	if a.Source == dockerinstall.SourceDistro {
		from = "the distribution's archive"
	}
	p.Effect = "Install " + strings.Join(targets, ", ") + " from " + from + ", with the dependencies APT lists."
	p.Consequences = []string{
		"APT downloads the packages and checks their signatures; maintainer scripts run as root. Docker's packages enable and start docker.service.",
		"Apply re-runs this simulation first and refuses if anything changed. Progress goes to the journal (journalctl -u " + dockerinstall.LogUnit + ").",
		"No rollback: if the install stops halfway, APT's own state shows what is installed; the outcome says so.",
	}
	if len(removals) > 0 {
		p.TypedConfirmation = dockerinstall.SwitchConfirmation
		p.DaemonRestart = true
		names := []string{}
		for _, r := range removals {
			names = append(names, r.Package)
		}
		p.Consequences = append(p.Consequences,
			"The distribution's "+strings.Join(names, ", ")+" are removed (not purged) because Docker's packages conflict with them.",
			"The Docker daemon stops and starts again: running containers stop and are started again only by their restart policies.",
			"Images, containers and volumes under /var/lib/docker are kept. There is no automatic way back to the distribution's packages.")
	}
	return p, nil
}

func dockerPackagesApply(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
	a, err := decodeDockerPackages(raw)
	if err != nil {
		return nil, err
	}
	if a.Token == "" || len(a.Targets) == 0 {
		return nil, badDocker("the plan token and the reviewed targets are required")
	}
	h, err := readDockerHost(env)
	if err != nil {
		return nil, err
	}
	if err := dockerPackagesGate(h, a.Source); err != nil {
		return nil, err
	}
	// The typed confirmation is checked before the token is used, so a typo
	// does not cost the review. Whether one is needed is decided by the
	// simulation below; a removal without it is refused there.
	if a.Confirm != "" && a.Confirm != dockerinstall.SwitchConfirmation {
		return nil, badDocker("the typed confirmation does not match \"" + dockerinstall.SwitchConfirmation + "\"")
	}
	changes, removals, state, err := dockerPackagesReview(ctx, env, h, a.Source, a.Targets)
	if err != nil {
		return nil, err
	}
	if len(removals) > 0 && a.Confirm != dockerinstall.SwitchConfirmation {
		return nil, badDocker("this install removes the distribution's Docker packages; type \"" + dockerinstall.SwitchConfirmation + "\" to confirm")
	}
	b, unlock, err := consumeDocker(env, a.Token, dockerPackagesApplyOp, a.Source, dockerPackagesTarget)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if state != b.StateDigest {
		return nil, conflictDocker("the packages, their candidates or the sources changed since the plan was made; nothing was installed. Review it again.")
	}
	rec, opID, err := dockerIntent(env, b, dockerPackagesApplyOp, a.Source, dockerPackagesTarget)
	if err != nil {
		return nil, err
	}
	out := dockerinstall.Outcome{OperationID: opID, Action: a.Source, Steps: []dockerinstall.Step{
		{Step: "re-simulate", OK: true, Detail: "APT's simulation still matches the plan (" + strconv.Itoa(len(changes)) + " installs, " + strconv.Itoa(len(removals)) + " removals)"}},
		Log: "journalctl -u " + dockerinstall.LogUnit}
	ictx, cancel := context.WithTimeout(ctx, dockerInstallLimit)
	res, rerr := env.dockerRoot(ictx, runner.RootDockerAptInstall, a.Targets...)
	cancel()
	switch {
	case rerr != nil && errors.Is(rerr, runner.ErrTimeout):
		out.Steps = append(out.Steps, dockerinstall.Step{Step: "install", Detail: "no answer in time"})
		return dockerFinish(env, rec, out, OutcomeUncertain, "The install did not finish in time and may still be running. See "+out.Log+" and check the installed packages before trying again.")
	case rerr != nil:
		out.Steps = append(out.Steps, dockerinstall.Step{Step: "install", Detail: "could not be started"})
		return dockerFinish(env, rec, out, OutcomeFailed, "apt-get could not be started (another APT run may be active). Nothing was installed by HomeControl.")
	case res.ExitCode != 0:
		out.Steps = append(out.Steps, dockerinstall.Step{Step: "install", Detail: "apt-get exited with status " + strconv.Itoa(res.ExitCode)})
	default:
		out.Steps = append(out.Steps, dockerinstall.Step{Step: "install", OK: true})
	}
	// Verify from dpkg's own state, not from apt-get's exit status alone.
	h2, herr := readDockerHost(env)
	ok := herr == nil && res.ExitCode == 0
	if herr == nil {
		for _, t := range a.Targets {
			n, v, _ := strings.Cut(t, "=")
			got := h2.installed[n]
			out.Installed = append(out.Installed, dockerinstall.Installed{Package: n, Version: got})
			if got != v {
				ok = false
				out.Steps = append(out.Steps, dockerinstall.Step{Step: "verify " + n, Detail: "installed version is " + orNone(got) + ", planned " + v})
			}
		}
		for _, r := range removals {
			if h2.installed[r.Package] != "" {
				ok = false
				out.Steps = append(out.Steps, dockerinstall.Step{Step: "verify " + r.Package + " removed", Detail: "still installed"})
			}
		}
	}
	if ok {
		out.Steps = append(out.Steps, dockerinstall.Step{Step: "verify packages", OK: true, Detail: "dpkg reports every planned version installed"})
	}
	out.DockerState = env.dockerServiceState(ctx)
	out.Steps = append(out.Steps, dockerinstall.Step{Step: "docker.service", OK: out.DockerState == "active", Detail: out.DockerState})
	if !ok {
		return dockerFinish(env, rec, out, OutcomeFailed, "The install did not complete as planned; see the steps and "+out.Log+". No rollback was attempted.")
	}
	msg := "Installed. Open Docker onboarding to see the engine and Compose."
	if out.DockerState != "active" {
		msg = "The packages are installed, but docker.service is " + out.DockerState + "; see journalctl -u docker.service."
	}
	return dockerFinish(env, rec, out, OutcomeSucceeded, msg)
}

func (env *Env) dockerServiceState(ctx context.Context) string {
	sctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var res runner.Result
	var err error
	if env.DockerAptRoot != nil {
		res, err = env.DockerAptRoot(sctx, runner.RootSystemctlShow, []string{"docker.service"})
	} else if env.RootExec != nil {
		res, err = env.RootExec.Run(sctx, runner.RootSystemctlShow, "docker.service")
	} else {
		return "unknown"
	}
	if err != nil || res.ExitCode != 0 {
		return "unknown"
	}
	for _, ln := range strings.Split(string(res.Stdout), "\n") {
		if v, ok := strings.CutPrefix(ln, "ActiveState="); ok && v != "" {
			return clean(v, 32)
		}
	}
	return "unknown"
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}
