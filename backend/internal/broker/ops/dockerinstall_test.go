// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package ops

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"homelab-control/backend/internal/aptapply"
	"homelab-control/backend/internal/broker/proto"
	"homelab-control/backend/internal/broker/runner"
	. "homelab-control/backend/internal/broker/types"
	"homelab-control/backend/internal/dockerinstall"
)

// dockerFake is a small model of an APT host: dpkg's installed set, whether
// Docker's lists were fetched, and the candidates each source offers. The
// fakes for the simulation, apt-cache policy, the root templates and
// hc-apt-apply all read and change it the way the real tools would.
type dockerFake struct {
	root      string
	key       []byte
	installed map[string]string
	updated   bool // apt-get update ran after Docker's source was added
	helper    []aptapply.Request
	rootRuns  []string
	extraRemv string // a package the simulation removes that is not a Docker conflict
	installRC int
}

var dockerVers = map[string]string{
	"docker-ce": "5:29.1.3-1~debian.13~trixie", "docker-ce-cli": "5:29.1.3-1~debian.13~trixie",
	"containerd.io": "2.2.1-1~debian.13~trixie", "docker-buildx-plugin": "0.30.1-1~debian.13~trixie",
	"docker-compose-plugin": "2.40.3-1~debian.13~trixie", "docker-ce-rootless-extras": "5:29.1.3-1~debian.13~trixie",
}

var distroVers = map[string]string{"docker.io": "26.1.5+dfsg1-9+b9", "docker-compose": "2.26.1-4", "containerd": "1.7.24~ds1-6+b4", "runc": "1.1.15+ds1-2+b4"}

func (f *dockerFake) write(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(f.root+p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.root+p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (f *dockerFake) saveStatus(t *testing.T) {
	var b strings.Builder
	names := make([]string, 0, len(f.installed))
	for n := range f.installed {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		fmt.Fprintf(&b, "Package: %s\nStatus: install ok installed\nVersion: %s\n\n", n, f.installed[n])
	}
	b.WriteString("Package: nginx\nStatus: install ok installed\nVersion: 1.0\n")
	f.write(t, "/var/lib/dpkg/status", b.String())
}

func (f *dockerFake) dockerSourceOK() bool {
	b, err := os.ReadFile(f.root + dockerinstall.SourcesPath)
	return err == nil && strings.Contains(string(b), "download.docker.com")
}

func (f *dockerFake) candidate(n string) (string, string) {
	if v, ok := dockerVers[n]; ok {
		if f.updated && f.dockerSourceOK() {
			return v, "https://download.docker.com/linux/debian trixie/stable"
		}
		return "", ""
	}
	if v, ok := distroVers[n]; ok {
		return v, "http://deb.debian.org/debian trixie/main"
	}
	return "1.0", "http://deb.debian.org/debian trixie/main"
}

func dockerEnv(t *testing.T, osRelease string) (*Env, *dockerFake) {
	t.Helper()
	env := mergerfsEnv(t)
	env.Actor.StepUpAt = time.Now().Unix()
	f := &dockerFake{root: t.TempDir(), installed: map[string]string{}}
	key, err := os.ReadFile("../../../../packaging/common/keys/docker.asc")
	if err != nil {
		t.Fatal(err)
	}
	f.key = key
	f.write(t, aptapply.OSRelease, osRelease)
	f.write(t, dockerinstall.ShippedKeyPath, string(key))
	f.write(t, "/etc/apt/sources.list.d/debian.sources", "Types: deb\nURIs: http://deb.debian.org/debian\nSuites: trixie\nComponents: main\nSigned-By: /usr/share/keyrings/debian-archive-keyring.gpg\n")
	f.saveStatus(t)
	sock := f.root + aptApplySock
	if err := os.MkdirAll(filepath.Dir(sock), 0o755); err != nil {
		t.Fatal(err)
	}
	if l, err := net.Listen("unix", sock); err == nil {
		t.Cleanup(func() { l.Close() })
	} else {
		t.Fatal(err)
	}
	env.Roots = Roots{Root: f.root}
	env.DockerArch = "amd64"
	env.AptApply = func(_ context.Context, req aptapply.Request) (aptapply.Result, error) {
		f.helper = append(f.helper, req)
		d := dockerinstall.ParseOSRelease(osRelease)
		d.Arch = "amd64"
		if _, err := os.Stat(f.root + dockerinstall.KeyringPath); os.IsNotExist(err) {
			f.write(t, dockerinstall.KeyringPath, string(f.key))
		}
		f.write(t, dockerinstall.SourcesPath, dockerinstall.RenderSources(d))
		return aptapply.Result{Version: 1, OK: true, Message: "Wrote."}, nil
	}
	env.DockerAptPolicy = func(_ context.Context, names []string) (string, error) {
		var b strings.Builder
		for _, n := range names {
			v, src := f.candidate(n)
			fmt.Fprintf(&b, "%s:\n  Installed: %s\n  Candidate: %s\n  Version table:\n", n, orNoneParen(f.installed[n]), orNoneParen(v))
			if v != "" {
				fmt.Fprintf(&b, "     %s 500\n        500 %s amd64 Packages\n", v, src)
			}
		}
		return b.String(), nil
	}
	env.DockerAptSimulate = func(_ context.Context, targets []string) (string, error) {
		var b strings.Builder
		docker := false
		for _, t := range targets {
			n, want, _ := strings.Cut(t, "=")
			v, _ := f.candidate(n)
			if v == "" {
				return "", fmt.Errorf("APT cannot install these packages: E: Package '%s' has no installation candidate", n)
			}
			if want != "" && want != v {
				return "", fmt.Errorf("APT cannot install these packages: E: Version '%s' for '%s' was not found", want, n)
			}
			if _, ok := dockerVers[n]; ok {
				docker = true
			}
		}
		if docker {
			for _, c := range []string{"docker.io", "containerd", "runc"} {
				if v := f.installed[c]; v != "" {
					fmt.Fprintf(&b, "Remv %s [%s]\n", c, v)
				}
			}
			if f.extraRemv != "" {
				fmt.Fprintf(&b, "Remv %s [1.0]\n", f.extraRemv)
			}
		}
		for _, t := range targets {
			n, _, _ := strings.Cut(t, "=")
			v, _ := f.candidate(n)
			if f.installed[n] == v {
				continue
			}
			fmt.Fprintf(&b, "Inst %s (%s Fake:trixie [amd64])\n", n, v)
		}
		if docker && f.installed["docker-ce-rootless-extras"] == "" {
			fmt.Fprintf(&b, "Inst docker-ce-rootless-extras (%s Docker CE:trixie [amd64])\n", dockerVers["docker-ce-rootless-extras"])
		}
		return b.String(), nil
	}
	env.DockerAptRoot = func(_ context.Context, tpl runner.RootTemplate, targets []string) (runner.Result, error) {
		argv, err := runner.RootArgv(tpl, targets...)
		if err != nil {
			return runner.Result{}, err
		}
		f.rootRuns = append(f.rootRuns, string(tpl)+" "+strings.Join(targets, " "))
		switch tpl {
		case runner.RootDockerAptUpdate:
			f.updated = true
		case runner.RootDockerAptInstall:
			if f.installRC != 0 {
				return runner.Result{ExitCode: f.installRC}, nil
			}
			for _, t := range targets {
				n, v, _ := strings.Cut(t, "=")
				f.installed[n] = v
				if _, ok := dockerVers[n]; ok {
					for _, c := range []string{"docker.io", "containerd", "runc"} {
						delete(f.installed, c)
					}
					f.installed["docker-ce-rootless-extras"] = dockerVers["docker-ce-rootless-extras"]
				}
			}
			f.saveStatus(t)
		case runner.RootSystemctlShow:
			return runner.Result{Stdout: []byte("Id=docker.service\nActiveState=active\n")}, nil
		}
		_ = argv
		return runner.Result{}, nil
	}
	return env, f
}

func orNoneParen(s string) string {
	if s == "" {
		return "(none)"
	}
	return s
}

const trixieRelease = "ID=debian\nVERSION_ID=\"13\"\nVERSION_CODENAME=trixie\n"

func status(t *testing.T, env *Env) dockerinstall.Status {
	t.Helper()
	got, err := dockerInstallStatus(context.Background(), env, raw(struct{}{}))
	if err != nil {
		t.Fatal(err)
	}
	return got.(dockerinstall.Status)
}

func TestDockerInstallCleanHost(t *testing.T) {
	env, f := dockerEnv(t, trixieRelease)
	st := status(t, env)
	if st.Engine != "none" || st.Next != dockerinstall.NextSourceDocker || !st.ShippedKey.OK || st.Source.State != dockerinstall.SourceAbsent || st.Helper != "available" {
		t.Fatalf("%+v", st)
	}
	p, err := dockerSourcePlan(context.Background(), env, raw(map[string]string{"source": "docker"}))
	if err != nil {
		t.Fatal(err)
	}
	sp := p.(dockerinstall.SourcePlan)
	if len(sp.Files) != 2 || sp.Files[0].Action != "create" || sp.Files[1].Path != dockerinstall.SourcesPath || !sp.StepUpRequired || sp.Risk != RiskDisruptive || len(f.helper) != 0 {
		t.Fatalf("%+v", sp)
	}
	// Missing step-up: refused, token kept, nothing written.
	env.Actor.StepUpAt = 0
	if _, err := dockerSourceApply(context.Background(), env, raw(map[string]string{"source": "docker", "token": sp.Token})); code(err) != proto.CodeStepUpRequired {
		t.Fatalf("no step-up: %v", err)
	}
	env.Actor.StepUpAt = time.Now().Unix()
	o, err := dockerSourceApply(context.Background(), env, raw(map[string]string{"source": "docker", "token": sp.Token}))
	if err != nil {
		t.Fatal(err)
	}
	out := o.(dockerinstall.Outcome)
	if out.Outcome != OutcomeSucceeded || len(f.helper) != 1 || f.helper[0].Action != aptapply.ActionDockerSource || !f.updated {
		t.Fatalf("%+v %+v", out, f.helper)
	}
	if st := status(t, env); st.Source.State != dockerinstall.SourceMatching || st.Next != dockerinstall.NextInstallDocker {
		t.Fatalf("%+v", st)
	}
	pp, err := dockerPackagesPlan(context.Background(), env, raw(map[string]string{"source": "docker"}))
	if err != nil {
		t.Fatal(err)
	}
	plan := pp.(dockerinstall.PackagesPlan)
	if len(plan.Targets) != 5 || len(plan.Removals) != 0 || plan.TypedConfirmation != "" || len(plan.Changes) != 6 ||
		!strings.Contains(plan.Changes[0].Release, "download.docker.com") {
		t.Fatalf("%+v", plan)
	}
	o, err = dockerPackagesApply(context.Background(), env, raw(map[string]any{"source": "docker", "targets": plan.Targets, "token": plan.Token}))
	if err != nil {
		t.Fatal(err)
	}
	out = o.(dockerinstall.Outcome)
	if out.Outcome != OutcomeSucceeded || out.DockerState != "active" || f.installed["docker-ce"] != dockerVers["docker-ce"] {
		t.Fatalf("%+v", out)
	}
	if st := status(t, env); st.Next != dockerinstall.NextNone || st.Engine != "docker-ce" || st.Compose != "docker-compose-plugin" {
		t.Fatalf("%+v", st)
	}
	if _, err := dockerPackagesPlan(context.Background(), env, raw(map[string]string{"source": "docker"})); code(err) != proto.CodeConflict {
		t.Fatalf("nothing to do: %v", err)
	}
}

func TestDockerInstallSwitchFromDockerIO(t *testing.T) {
	env, f := dockerEnv(t, trixieRelease)
	for _, n := range []string{"docker.io", "containerd", "runc", "docker-compose"} {
		f.installed[n] = distroVers[n]
	}
	f.saveStatus(t)
	st := status(t, env)
	if st.Engine != "docker.io" || st.Compose != "docker-compose" || st.Next != dockerinstall.NextNone || !slices.Contains(st.Alternatives, dockerinstall.NextSwitchDocker) {
		t.Fatalf("%+v", st)
	}
	p, _ := dockerSourcePlan(context.Background(), env, raw(map[string]string{"source": "docker"}))
	if _, err := dockerSourceApply(context.Background(), env, raw(map[string]string{"source": "docker", "token": p.(dockerinstall.SourcePlan).Token})); err != nil {
		t.Fatal(err)
	}
	pp, err := dockerPackagesPlan(context.Background(), env, raw(map[string]string{"source": "docker"}))
	if err != nil {
		t.Fatal(err)
	}
	plan := pp.(dockerinstall.PackagesPlan)
	if len(plan.Removals) != 3 || plan.TypedConfirmation != dockerinstall.SwitchConfirmation || !plan.DaemonRestart {
		t.Fatalf("%+v", plan)
	}
	args := map[string]any{"source": "docker", "targets": plan.Targets, "token": plan.Token}
	// Missing and wrong confirmation: refused before the token is used.
	if _, err := dockerPackagesApply(context.Background(), env, raw(args)); code(err) != proto.CodeBadRequest {
		t.Fatalf("missing confirm: %v", err)
	}
	args["confirm"] = "yes"
	if _, err := dockerPackagesApply(context.Background(), env, raw(args)); code(err) != proto.CodeBadRequest {
		t.Fatalf("wrong confirm: %v", err)
	}
	if slices.ContainsFunc(f.rootRuns, func(s string) bool { return strings.HasPrefix(s, "docker-apt.install") }) {
		t.Fatal("installed without confirmation")
	}
	args["confirm"] = dockerinstall.SwitchConfirmation
	o, err := dockerPackagesApply(context.Background(), env, raw(args))
	if err != nil {
		t.Fatal(err)
	}
	if out := o.(dockerinstall.Outcome); out.Outcome != OutcomeSucceeded || f.installed["docker.io"] != "" || f.installed["docker-ce"] == "" {
		t.Fatalf("%+v %v", out, f.installed)
	}
}

func TestDockerInstallReusesMatchingSource(t *testing.T) {
	env, f := dockerEnv(t, trixieRelease)
	f.write(t, dockerinstall.KeyringPath, string(f.key))
	f.write(t, dockerinstall.SourcesPath, "Types: deb\nURIs: https://download.docker.com/linux/debian\nSuites: trixie\nComponents: stable\nSigned-By: /etc/apt/keyrings/docker.asc\n")
	st := status(t, env)
	if st.Source.State != dockerinstall.SourceMatching || st.Next != dockerinstall.NextSourceDocker {
		t.Fatalf("%+v", st)
	}
	p, err := dockerSourcePlan(context.Background(), env, raw(map[string]string{"source": "docker"}))
	if err != nil {
		t.Fatal(err)
	}
	sp := p.(dockerinstall.SourcePlan)
	if len(sp.Files) != 1 || sp.Files[0].Action != "reuse" {
		t.Fatalf("%+v", sp)
	}
	if _, err := dockerSourceApply(context.Background(), env, raw(map[string]string{"source": "docker", "token": sp.Token})); err != nil || len(f.helper) != 0 {
		t.Fatalf("%v helper=%d", err, len(f.helper))
	}
}

func TestDockerInstallRefusals(t *testing.T) {
	t.Run("mismatch", func(t *testing.T) {
		env, f := dockerEnv(t, trixieRelease)
		f.write(t, dockerinstall.ListPath, "deb [signed-by=/etc/apt/keyrings/other.gpg] https://download.docker.com/linux/debian trixie stable\n")
		st := status(t, env)
		if st.Source.State != dockerinstall.SourceMismatch || st.Next != dockerinstall.NextInstallDistro || len(st.Source.Reasons) == 0 {
			t.Fatalf("%+v", st)
		}
		if _, err := dockerSourcePlan(context.Background(), env, raw(map[string]string{"source": "docker"})); code(err) != proto.CodeConflict {
			t.Fatalf("%v", err)
		}
		if _, err := dockerPackagesPlan(context.Background(), env, raw(map[string]string{"source": "docker"})); code(err) != proto.CodeConflict {
			t.Fatalf("%v", err)
		}
		if len(f.helper) != 0 || len(f.rootRuns) != 0 {
			t.Fatal("wrote or ran something")
		}
	})
	t.Run("badkey", func(t *testing.T) {
		env, f := dockerEnv(t, trixieRelease)
		f.write(t, dockerinstall.ShippedKeyPath, strings.Replace(string(f.key), "mQINBFit", "mQINBFiu", 1))
		st := status(t, env)
		if st.ShippedKey.OK || st.ShippedKey.Error == "" || st.Next == dockerinstall.NextSourceDocker {
			t.Fatalf("%+v", st)
		}
		if _, err := dockerSourcePlan(context.Background(), env, raw(map[string]string{"source": "docker"})); code(err) != proto.CodeConflict {
			t.Fatalf("%v", err)
		}
		if len(f.helper) != 0 || len(f.rootRuns) != 0 {
			t.Fatal("wrote or ran something")
		}
	})
	t.Run("keyring", func(t *testing.T) {
		env, f := dockerEnv(t, trixieRelease)
		f.write(t, dockerinstall.KeyringPath, "junk")
		if _, err := dockerSourcePlan(context.Background(), env, raw(map[string]string{"source": "docker"})); code(err) != proto.CodeConflict {
			t.Fatalf("%v", err)
		}
	})
	t.Run("nohelper", func(t *testing.T) {
		env, f := dockerEnv(t, trixieRelease)
		os.Remove(f.root + aptApplySock)
		if _, err := dockerSourcePlan(context.Background(), env, raw(map[string]string{"source": "docker"})); code(err) != proto.CodeUnavailable {
			t.Fatalf("%v", err)
		}
	})
	t.Run("stale", func(t *testing.T) {
		env, f := dockerEnv(t, trixieRelease)
		p, _ := dockerSourcePlan(context.Background(), env, raw(map[string]string{"source": "docker"}))
		f.write(t, "/etc/apt/sources.list.d/extra.list", "deb https://download.docker.com/linux/debian trixie stable\n")
		if _, err := dockerSourceApply(context.Background(), env, raw(map[string]string{"source": "docker", "token": p.(dockerinstall.SourcePlan).Token})); code(err) != proto.CodeConflict {
			t.Fatalf("%v", err)
		}
		if len(f.helper) != 0 {
			t.Fatal("wrote after the host changed")
		}
	})
	t.Run("extraremove", func(t *testing.T) {
		env, f := dockerEnv(t, trixieRelease)
		p, _ := dockerSourcePlan(context.Background(), env, raw(map[string]string{"source": "docker"}))
		_, _ = dockerSourceApply(context.Background(), env, raw(map[string]string{"source": "docker", "token": p.(dockerinstall.SourcePlan).Token}))
		f.extraRemv = "openssh-server"
		if _, err := dockerPackagesPlan(context.Background(), env, raw(map[string]string{"source": "docker"})); code(err) != proto.CodeConflict {
			t.Fatalf("%v", err)
		}
	})
	t.Run("targets", func(t *testing.T) {
		env, f := dockerEnv(t, trixieRelease)
		p, _ := dockerSourcePlan(context.Background(), env, raw(map[string]string{"source": "docker"}))
		_, _ = dockerSourceApply(context.Background(), env, raw(map[string]string{"source": "docker", "token": p.(dockerinstall.SourcePlan).Token}))
		pp, err := dockerPackagesPlan(context.Background(), env, raw(map[string]string{"source": "docker"}))
		if err != nil {
			t.Fatal(err)
		}
		plan := pp.(dockerinstall.PackagesPlan)
		tg := slices.Clone(plan.Targets[:4])
		if _, err := dockerPackagesApply(context.Background(), env, raw(map[string]any{"source": "docker", "targets": tg, "token": plan.Token})); code(err) != proto.CodeConflict {
			t.Fatalf("%v", err)
		}
		if _, err := dockerPackagesApply(context.Background(), env, raw(map[string]any{"source": "docker", "targets": []string{"nginx=1.0"}, "token": plan.Token})); code(err) != proto.CodeBadRequest {
			t.Fatalf("%v", err)
		}
		_ = f
	})
	t.Run("failed", func(t *testing.T) {
		env, f := dockerEnv(t, trixieRelease)
		p, _ := dockerSourcePlan(context.Background(), env, raw(map[string]string{"source": "docker"}))
		_, _ = dockerSourceApply(context.Background(), env, raw(map[string]string{"source": "docker", "token": p.(dockerinstall.SourcePlan).Token}))
		pp, _ := dockerPackagesPlan(context.Background(), env, raw(map[string]string{"source": "docker"}))
		plan := pp.(dockerinstall.PackagesPlan)
		f.installRC = 100
		o, err := dockerPackagesApply(context.Background(), env, raw(map[string]any{"source": "docker", "targets": plan.Targets, "token": plan.Token}))
		if err != nil || o.(dockerinstall.Outcome).Outcome != OutcomeFailed {
			t.Fatalf("%+v %v", o, err)
		}
		n := 0
		for _, r := range f.rootRuns {
			if strings.HasPrefix(r, "docker-apt.install") {
				n++
			}
		}
		if n != 1 {
			t.Fatalf("install ran %d times", n)
		}
	})
	t.Run("nosession", func(t *testing.T) {
		env, _ := dockerEnv(t, trixieRelease)
		env.Actor = proto.Actor{}
		if _, err := dockerSourcePlan(context.Background(), env, raw(map[string]string{"source": "docker"})); code(err) != proto.CodeForbidden {
			t.Fatalf("%v", err)
		}
	})
	t.Run("badargs", func(t *testing.T) {
		env, _ := dockerEnv(t, trixieRelease)
		for _, a := range []any{map[string]string{"source": "ppa"}, map[string]string{"source": "docker", "uri": "x"}, map[string]any{"source": "docker", "targets": []string{"docker-ce=1"}}} {
			if _, err := dockerPackagesPlan(context.Background(), env, raw(a)); code(err) != proto.CodeBadRequest {
				t.Errorf("%v: %v", a, err)
			}
		}
	})
}

func TestDockerInstallFallbackWithoutDockerSuite(t *testing.T) {
	env, f := dockerEnv(t, "ID=debian\nVERSION_CODENAME=forky\n")
	st := status(t, env)
	if st.DockerSuite || st.Next != dockerinstall.NextInstallDistro {
		t.Fatalf("%+v", st)
	}
	if _, err := dockerSourcePlan(context.Background(), env, raw(map[string]string{"source": "docker"})); code(err) != proto.CodeConflict {
		t.Fatalf("%v", err)
	}
	p, err := dockerSourcePlan(context.Background(), env, raw(map[string]string{"source": "distro"}))
	if err != nil || len(p.(dockerinstall.SourcePlan).Files) != 0 {
		t.Fatalf("%+v %v", p, err)
	}
	if _, err := dockerSourceApply(context.Background(), env, raw(map[string]string{"source": "distro", "token": p.(dockerinstall.SourcePlan).Token})); err != nil || len(f.helper) != 0 {
		t.Fatalf("%v", err)
	}
	pp, err := dockerPackagesPlan(context.Background(), env, raw(map[string]string{"source": "distro"}))
	if err != nil {
		t.Fatal(err)
	}
	plan := pp.(dockerinstall.PackagesPlan)
	if strings.Join(plan.Targets, " ") != "docker-compose=2.26.1-4 docker.io=26.1.5+dfsg1-9+b9" || len(plan.Removals) != 0 {
		t.Fatalf("%+v", plan)
	}
	o, err := dockerPackagesApply(context.Background(), env, raw(map[string]any{"source": "distro", "targets": plan.Targets, "token": plan.Token}))
	if err != nil || o.(dockerinstall.Outcome).Outcome != OutcomeSucceeded {
		t.Fatalf("%+v %v", o, err)
	}
	if st := status(t, env); st.Engine != "docker.io" || st.Compose != "docker-compose" || st.Next != dockerinstall.NextNone {
		t.Fatalf("%+v", st)
	}
}
