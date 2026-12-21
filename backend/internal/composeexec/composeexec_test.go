// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package composeexec

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"homelab-control/backend/internal/composeinfo"
	"homelab-control/backend/internal/dockerinfo"
	"homelab-control/backend/internal/dockerprobe"
)

// Labelled fixtures: a fake host root with one HomeControl project
// (/srv/stacks/web) and one dockhand project (/opt/dockhand/media). Docker is
// never contacted; the runner and the Engine API facts are fakes.

const secretValue = "hunter2-secret-value"

type fakeHost struct {
	t     *testing.T
	root  string
	h     *Helper
	cmds  []Cmd
	facts map[string]dockerprobe.ProjectFacts
	// exit and output per verb (the argv tail after the files)
	out map[string]string
}

func writeFile(t *testing.T, p, s string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), mode); err != nil {
		t.Fatal(err)
	}
}

func newHost(t *testing.T) *fakeHost {
	t.Helper()
	root := t.TempDir()
	cfg := `{"version":1,"endpoints":[{"id":"system","label":"System Docker","mode":"rootful","socket":"/run/docker.sock"}],"stacksRoot":"/srv/stacks","managers":[{"kind":"dockhand","root":"/opt/dockhand"}]}`
	writeFile(t, filepath.Join(root, dockerinfo.ConfigPath), cfg, 0o644)
	writeFile(t, filepath.Join(root, "srv/stacks/web/compose.yaml"), "services:\n  web:\n    image: nginx:1.27\n", 0o644)
	writeFile(t, filepath.Join(root, "srv/stacks/web/homecontrol.json"), "{}\n", 0o644)
	writeFile(t, filepath.Join(root, "srv/stacks/web/.env"), "DB_PASSWORD="+secretValue+"\nTZ=UTC\n", 0o600)
	writeFile(t, filepath.Join(root, "opt/dockhand/media/compose.yaml"), "services:\n  app:\n    image: busybox\n", 0o644)
	f := &fakeHost{t: t, root: root, out: map[string]string{}}
	f.facts = map[string]dockerprobe.ProjectFacts{
		"web": {Containers: []dockerprobe.ProjectContainer{{Service: "web", State: "running", WorkingDir: "/srv/stacks/web", ConfigFiles: "/srv/stacks/web/compose.yaml", AnonVolumes: []string{"x"}}},
			Volumes: []string{"web_data"}},
		"media": {Containers: []dockerprobe.ProjectContainer{{Service: "app", State: "running", WorkingDir: "/opt/dockhand/media", ConfigFiles: "/opt/dockhand/media/compose.yaml"}}},
	}
	f.h = &Helper{
		Probe:    &dockerprobe.Probe{Root: root, SocketUID: os.Getuid()},
		StateDir: filepath.Join(root, StateDir),
		Now:      func() time.Time { return time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC) },
		Facts: func(_ context.Context, _ dockerinfo.EndpointConfig, p string) (dockerprobe.ProjectFacts, error) {
			return f.facts[p], nil
		},
		PrimaryGID: func(int) (int, error) { return 1000, nil },
	}
	f.h.Run = f.run
	return f
}

// run is the fake docker CLI: config --quiet fails on a file containing
// INVALID and echoes the .env secret the way a real interpolation error might.
func (f *fakeHost) run(_ context.Context, c Cmd) (int, string, error) {
	f.cmds = append(f.cmds, c)
	if !ValidArgv(c.Argv) {
		f.t.Fatalf("runner got argv outside the grammar: %q", c.Argv)
	}
	joined := strings.Join(c.Argv, " ")
	switch {
	case strings.HasSuffix(joined, "config --quiet"):
		for i, a := range c.Argv {
			if a == "-f" {
				b, _ := os.ReadFile(filepath.Join(f.root, c.Argv[i+1]))
				if strings.Contains(string(b), "INVALID") {
					return 15, "yaml: line 2: mapping values are not allowed here (DB_PASSWORD=" + secretValue + ")", nil
				}
			}
		}
		return 0, "", nil
	case strings.HasSuffix(joined, "config --services"):
		if strings.Contains(joined, "/opt/dockhand/media") {
			return 0, "app\n", nil
		}
		return 0, "web\n", nil
	case strings.HasSuffix(joined, "--format json"):
		return 0, `{"services":{"web":{"image":"lscr.io/linuxserver/nginx:latest","init":true}}}`, nil
	}
	return 0, "Container web Started; PIN=12; transformed=value; password " + secretValue, nil
}

func (f *fakeHost) do(req composeinfo.Request) composeinfo.Result {
	f.t.Helper()
	req.Version, req.Endpoint = composeinfo.ProtocolVersion, "system"
	return f.h.Handle(context.Background(), req)
}

func (f *fakeHost) ranVerb(tail string) bool {
	for _, c := range f.cmds {
		if strings.HasSuffix(strings.Join(c.Argv, " "), tail) {
			return true
		}
	}
	return false
}

func noSecret(t *testing.T, what string, v any) {
	t.Helper()
	b, _ := json.Marshal(v)
	if strings.Contains(string(b), secretValue) {
		t.Fatalf("%s carries a .env value: %s", what, b)
	}
}

func TestLifecycleOwnProject(t *testing.T) {
	f := newHost(t)
	rv := f.do(composeinfo.Request{Kind: composeinfo.KindLifecycle, Mode: composeinfo.ModeReview, Project: "web", Action: composeinfo.ActionUp})
	if rv.Refused != "" || rv.Digest == "" || !rv.Project.Writable || rv.Project.Owner != dockerinfo.OwnerHomeControl {
		t.Fatalf("review %+v", rv)
	}
	want := "docker compose --ansi never --project-name web --project-directory /srv/stacks/web -f /srv/stacks/web/compose.yaml up --detach --no-build"
	if got := strings.Join(rv.Review.Commands[0], " "); got != want {
		t.Fatalf("argv %s", got)
	}
	if f.ranVerb("up --detach --no-build") {
		t.Fatal("review ran the command")
	}
	bad := f.do(composeinfo.Request{Kind: composeinfo.KindLifecycle, Mode: composeinfo.ModeApply, Project: "web", Action: composeinfo.ActionUp, Digest: strings.Repeat("0", 64)})
	if !bad.Conflict || bad.Run != nil || f.ranVerb("up --detach --no-build") {
		t.Fatalf("stale digest ran: %+v", bad)
	}
	ap := f.do(composeinfo.Request{Kind: composeinfo.KindLifecycle, Mode: composeinfo.ModeApply, Project: "web", Action: composeinfo.ActionUp, Digest: rv.Digest})
	if ap.Refused != "" || ap.Run == nil || ap.Run.Steps[0].ExitCode != 0 || ap.Run.Observed == nil || ap.Run.Observed.Running != 1 {
		t.Fatalf("apply %+v", ap)
	}
	if ap.Run.Steps[0].Output != composeinfo.Mask {
		t.Fatalf("output not masked: %q", ap.Run.Steps[0].Output)
	}
	noSecret(t, "apply result", ap)
	last := f.cmds[len(f.cmds)-1]
	env := strings.Join(last.Env, " ")
	if last.UID != -1 || !strings.Contains(env, "DOCKER_HOST=unix:///run/docker.sock") || strings.Contains(env, secretValue) || last.Dir == "" {
		t.Fatalf("cmd %+v", last)
	}
	// recreate needs a service Compose knows.
	if r := f.do(composeinfo.Request{Kind: composeinfo.KindLifecycle, Mode: composeinfo.ModeReview, Project: "web", Action: composeinfo.ActionRecreate, Service: "db"}); r.Refused == "" {
		t.Fatal("recreate of an unknown service accepted")
	}
	if r := f.do(composeinfo.Request{Kind: composeinfo.KindLifecycle, Mode: composeinfo.ModeReview, Project: "web", Action: composeinfo.ActionRecreate, Service: "web"}); r.Refused != "" ||
		!strings.HasSuffix(strings.Join(r.Review.Commands[0], " "), "up --detach --no-build --no-deps --force-recreate web") {
		t.Fatalf("recreate %+v", r)
	}
	// An unknown project is not found.
	if r := f.do(composeinfo.Request{Kind: composeinfo.KindLifecycle, Mode: composeinfo.ModeReview, Project: "nope", Action: composeinfo.ActionUp}); !r.NotFound {
		t.Fatalf("unknown project %+v", r)
	}
}

func TestDestroyNeedsTypedName(t *testing.T) {
	f := newHost(t)
	rv := f.do(composeinfo.Request{Kind: composeinfo.KindDestroy, Mode: composeinfo.ModeReview, Project: "web", Action: composeinfo.ActionDownVolumes})
	if rv.Refused != "" || rv.Review.Risk != composeinfo.RiskDestructive || rv.Review.ConfirmText != "web" || len(rv.Review.Volumes) != 1 || rv.Review.Volumes[0] != "web_data" {
		t.Fatalf("review %+v", rv)
	}
	if !strings.Contains(strings.Join(rv.Review.Consequences, " "), "1 anonymous volume") {
		t.Fatalf("consequences %v", rv.Review.Consequences)
	}
	for _, confirm := range []string{"", "Web", "media"} {
		r := f.do(composeinfo.Request{Kind: composeinfo.KindDestroy, Mode: composeinfo.ModeApply, Project: "web", Action: composeinfo.ActionDownVolumes, Digest: rv.Digest, Confirm: confirm})
		if r.Refused == "" || r.Run != nil {
			t.Fatalf("confirm %q ran: %+v", confirm, r)
		}
	}
	if f.ranVerb("down --volumes") {
		t.Fatal("down --volumes ran without the typed name")
	}
	// Even a same-count replacement changes the destructive authorization.
	f.facts["web"].Containers[0].AnonVolumes[0] = "replacement"
	changed := f.do(composeinfo.Request{Kind: composeinfo.KindDestroy, Mode: composeinfo.ModeApply, Project: "web", Action: composeinfo.ActionDownVolumes, Digest: rv.Digest, Confirm: "web"})
	if !changed.Conflict || changed.Run != nil || f.ranVerb("down --volumes") {
		t.Fatalf("changed anonymous volume: %+v", changed)
	}
	f.facts["web"].Containers[0].AnonVolumes[0] = "x"
	// A new volume after the review changes the digest.
	f.facts["web"] = dockerprobe.ProjectFacts{Containers: f.facts["web"].Containers, Volumes: []string{"web_data", "web_new"}}
	if r := f.do(composeinfo.Request{Kind: composeinfo.KindDestroy, Mode: composeinfo.ModeApply, Project: "web", Action: composeinfo.ActionDownVolumes, Digest: rv.Digest, Confirm: "web"}); !r.Conflict {
		t.Fatalf("changed volume list not refused: %+v", r)
	}
	rv = f.do(composeinfo.Request{Kind: composeinfo.KindDestroy, Mode: composeinfo.ModeReview, Project: "web", Action: composeinfo.ActionDownVolumes})
	r := f.do(composeinfo.Request{Kind: composeinfo.KindDestroy, Mode: composeinfo.ModeApply, Project: "web", Action: composeinfo.ActionDownVolumes, Digest: rv.Digest, Confirm: "web"})
	if r.Refused != "" || !f.ranVerb("down --volumes") {
		t.Fatalf("destroy %+v", r)
	}
}

func TestAdoptionGatesWrites(t *testing.T) {
	f := newHost(t)
	life := composeinfo.Request{Kind: composeinfo.KindLifecycle, Mode: composeinfo.ModeReview, Project: "media", Action: composeinfo.ActionRestart}
	r := f.do(life)
	if r.Refused == "" || !strings.Contains(r.Refused, "dockhand") || r.Project.Writable || f.ranVerb("restart") {
		t.Fatalf("unadopted project not refused: %+v", r)
	}
	// HomeControl's own project needs no adoption.
	if r := f.do(composeinfo.Request{Kind: composeinfo.KindAdopt, Mode: composeinfo.ModeReview, Project: "web", Action: composeinfo.ActionAdopt}); r.Refused == "" {
		t.Fatal("own project adopted")
	}
	rv := f.do(composeinfo.Request{Kind: composeinfo.KindAdopt, Mode: composeinfo.ModeReview, Project: "media", Action: composeinfo.ActionAdopt})
	if rv.Refused != "" || len(rv.Review.AdoptFiles) != 2 || rv.Review.ReAdoption {
		t.Fatalf("adopt review %+v", rv)
	}
	ap := f.do(composeinfo.Request{Kind: composeinfo.KindAdopt, Mode: composeinfo.ModeApply, Project: "media", Action: composeinfo.ActionAdopt, Digest: rv.Digest, Actor: "alice"})
	if ap.Refused != "" || ap.Run == nil || !ap.Run.Adopted {
		t.Fatalf("adopt apply %+v", ap)
	}
	st, err := os.Stat(filepath.Join(f.root, composeinfo.AdoptionPath))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("adoption record %v %v", st, err)
	}
	if r := f.do(life); r.Refused != "" || !r.Project.Writable || r.Project.Adoption == nil || !r.Project.Adoption.Current {
		t.Fatalf("adopted project refused: %+v", r)
	}
	// Another manager edits the file: writes stop until it is adopted again.
	writeFile(t, filepath.Join(f.root, "opt/dockhand/media/compose.yaml"), "services:\n  app:\n    image: busybox:1.37\n", 0o644)
	r = f.do(life)
	if r.Refused == "" || !strings.Contains(r.Refused, "changed since it was adopted") || r.Project.Adoption.Changed[0] != "compose.yaml" {
		t.Fatalf("changed project not refused: %+v", r)
	}
	rv = f.do(composeinfo.Request{Kind: composeinfo.KindAdopt, Mode: composeinfo.ModeReview, Project: "media", Action: composeinfo.ActionAdopt})
	if rv.Refused != "" || !rv.Review.ReAdoption {
		t.Fatalf("re-adoption review %+v", rv)
	}
	// Changing the file again between review and apply is refused.
	writeFile(t, filepath.Join(f.root, "opt/dockhand/media/compose.yaml"), "services:\n  app:\n    image: busybox:1.38\n", 0o644)
	if ap := f.do(composeinfo.Request{Kind: composeinfo.KindAdopt, Mode: composeinfo.ModeApply, Project: "media", Action: composeinfo.ActionAdopt, Digest: rv.Digest}); !ap.Conflict {
		t.Fatalf("adopt of changed files not refused: %+v", ap)
	}
}

func hashOf(t *testing.T, p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return composeinfo.Hash(b)
}

func TestEditComposeFile(t *testing.T) {
	f := newHost(t)
	p := filepath.Join(f.root, "srv/stacks/web/compose.yaml")
	base := hashOf(t, p)
	newText := "services:\n  web:\n    image: nginx:1.28\n"
	edit := func(mode, b, content, digest string) composeinfo.Result {
		return f.do(composeinfo.Request{Kind: composeinfo.KindEdit, Mode: mode, Project: "web", Action: composeinfo.ActionEdit, Digest: digest,
			Edit: &composeinfo.Edit{File: "compose.yaml", Base: b, Content: &content}})
	}
	if r := edit(composeinfo.ModeReview, strings.Repeat("a", 64), newText, ""); !r.Conflict || r.Refused == "" {
		t.Fatalf("stale base not refused: %+v", r)
	}
	r := edit(composeinfo.ModeReview, base, "services:\n  web: INVALID: x\n", "")
	if r.Refused == "" || r.Review == nil || r.Review.Validation.OK || r.Digest != "" {
		t.Fatalf("invalid yaml not refused: %+v", r)
	}
	noSecret(t, "invalid yaml review", r)
	if !strings.Contains(r.Review.Validation.Message, composeinfo.Mask) {
		t.Fatalf("validation message not masked: %q", r.Review.Validation.Message)
	}
	leftovers, _ := filepath.Glob(filepath.Join(f.root, "srv/stacks/web/.compose.yaml.hc-*"))
	if len(leftovers) != 0 || hashOf(t, p) != base {
		t.Fatalf("candidate left behind or file changed: %v", leftovers)
	}
	rv := edit(composeinfo.ModeReview, base, newText, "")
	if rv.Refused != "" || !strings.Contains(rv.Review.Diff, "+    image: nginx:1.28") || rv.Review.NewSHA256 != composeinfo.Hash([]byte(newText)) {
		t.Fatalf("review %+v", rv)
	}
	if len(rv.Review.Validation.Warnings) != 1 || !strings.Contains(rv.Review.Validation.Warnings[0], "init") {
		t.Fatalf("LinuxServer.io warning %v", rv.Review.Validation.Warnings)
	}
	if hashOf(t, p) != base {
		t.Fatal("review wrote the file")
	}
	// A different content with the same token is refused.
	if r := edit(composeinfo.ModeApply, base, newText+"# extra\n", rv.Digest); !r.Conflict {
		t.Fatalf("other content applied: %+v", r)
	}
	ap := edit(composeinfo.ModeApply, base, newText, rv.Digest)
	if ap.Refused != "" || ap.Run == nil || ap.Run.Backup == "" {
		t.Fatalf("apply %+v", ap)
	}
	if b, _ := os.ReadFile(p); string(b) != newText {
		t.Fatalf("file %q", b)
	}
	if b, err := os.ReadFile(ap.Run.Backup); err != nil || !strings.Contains(string(b), "nginx:1.27") {
		t.Fatalf("backup %q %v", b, err)
	}
	if st, _ := os.Stat(p); st.Mode().Perm() != 0o644 {
		t.Fatalf("mode changed to %v", st.Mode())
	}
	// Applying the same token again is a stale base now.
	if r := edit(composeinfo.ModeApply, base, newText, rv.Digest); !r.Conflict {
		t.Fatalf("second apply %+v", r)
	}
}

func TestEditEnvAndReveal(t *testing.T) {
	f := newHost(t)
	src := f.do(composeinfo.Request{Kind: composeinfo.KindSource, Mode: composeinfo.ModeRead, Project: "web"})
	if src.Refused != "" || src.Source == nil || len(src.Source.Files) != 1 || !src.Source.Env.Exists || len(src.Source.Env.Entries) != 2 {
		t.Fatalf("source %+v", src)
	}
	noSecret(t, "source", src)
	rev := f.do(composeinfo.Request{Kind: composeinfo.KindReveal, Mode: composeinfo.ModeRead, Project: "web", Key: "DB_PASSWORD"})
	if rev.Value == nil || *rev.Value != secretValue {
		t.Fatalf("reveal %+v", rev)
	}
	if r := f.do(composeinfo.Request{Kind: composeinfo.KindReveal, Mode: composeinfo.ModeRead, Project: "web", Key: "MISSING"}); r.Refused == "" || r.Value != nil {
		t.Fatalf("reveal of a missing key %+v", r)
	}
	envPath := filepath.Join(f.root, "srv/stacks/web/.env")
	base := hashOf(t, envPath)
	newSecret := "new-secret-value-42"
	req := func(mode, digest string) composeinfo.Request {
		return composeinfo.Request{Kind: composeinfo.KindEdit, Mode: mode, Project: "web", Action: composeinfo.ActionEdit, Digest: digest,
			Edit: &composeinfo.Edit{File: ".env", Base: base, Set: map[string]string{"DB_PASSWORD": newSecret, "NEW_KEY": "x"}, Unset: []string{"TZ"}}}
	}
	rv := f.do(req(composeinfo.ModeReview, ""))
	if rv.Refused != "" || len(rv.Review.EnvChanges) != 3 || rv.Review.Diff != "" {
		t.Fatalf("env review %+v", rv)
	}
	noSecret(t, "env review", rv)
	if b, _ := json.Marshal(rv); strings.Contains(string(b), newSecret) {
		t.Fatalf("env review carries the new value: %s", b)
	}
	ap := f.do(req(composeinfo.ModeApply, rv.Digest))
	if ap.Refused != "" {
		t.Fatalf("env apply %+v", ap)
	}
	b, _ := os.ReadFile(envPath)
	if string(b) != "DB_PASSWORD="+newSecret+"\nNEW_KEY=x\n" {
		t.Fatalf(".env %q", b)
	}
	if st, _ := os.Stat(envPath); st.Mode().Perm() != 0o600 {
		t.Fatalf(".env mode %v", st.Mode())
	}
	if bk, err := os.Stat(ap.Run.Backup); err != nil || bk.Mode().Perm() != 0o600 {
		t.Fatalf("backup %v %v", bk, err)
	}
	// A missing .env is created with an empty base.
	f2 := newHost(t)
	os.Remove(filepath.Join(f2.root, "opt/dockhand/media/.env"))
	rv = f2.do(composeinfo.Request{Kind: composeinfo.KindAdopt, Mode: composeinfo.ModeReview, Project: "media", Action: composeinfo.ActionAdopt})
	f2.do(composeinfo.Request{Kind: composeinfo.KindAdopt, Mode: composeinfo.ModeApply, Project: "media", Action: composeinfo.ActionAdopt, Digest: rv.Digest})
	create := composeinfo.Request{Kind: composeinfo.KindEdit, Mode: composeinfo.ModeReview, Project: "media", Action: composeinfo.ActionEdit,
		Edit: &composeinfo.Edit{File: ".env", Base: "", Set: map[string]string{"A": "1"}}}
	rv = f2.do(create)
	if rv.Refused != "" {
		t.Fatalf("new .env review %+v", rv)
	}
	create.Mode, create.Digest = composeinfo.ModeApply, rv.Digest
	if ap := f2.do(create); ap.Refused != "" || !ap.Run.Adopted {
		t.Fatalf("new .env apply %+v", ap)
	}
	// HomeControl's own write kept the project adopted.
	if r := f2.do(composeinfo.Request{Kind: composeinfo.KindLifecycle, Mode: composeinfo.ModeReview, Project: "media", Action: composeinfo.ActionUp}); r.Refused != "" {
		t.Fatalf("own edit broke the adoption: %+v", r)
	}
}

func TestSymlinkedComposeFileRefused(t *testing.T) {
	f := newHost(t)
	dir := filepath.Join(f.root, "srv/stacks/web")
	os.Remove(filepath.Join(dir, "compose.yaml"))
	writeFile(t, filepath.Join(f.root, "etc/shadow-like"), "secret\n", 0o600)
	if err := os.Symlink(filepath.Join(f.root, "etc/shadow-like"), filepath.Join(dir, "compose.yaml")); err != nil {
		t.Fatal(err)
	}
	r := f.do(composeinfo.Request{Kind: composeinfo.KindSource, Mode: composeinfo.ModeRead, Project: "web"})
	if r.Refused == "" || r.Source != nil {
		t.Fatalf("symlinked compose file read: %+v", r)
	}
}

func TestValidArgvClosed(t *testing.T) {
	ok := composeArgv("web", "/srv/stacks/web", []string{"compose.yaml"}, ".env", composeinfo.ActionDown, "")
	if !ValidArgv(ok) {
		t.Fatalf("valid argv refused: %q", ok)
	}
	base := baseArgv("web", "/srv/stacks/web", []string{"compose.yaml"}, "")
	for name, argv := range map[string][]string{
		"down -v":          append(append([]string{}, base...), "down", "-v"),
		"exec":             append(append([]string{}, base...), "exec", "web", "sh"),
		"run":              append(append([]string{}, base...), "run", "web"),
		"extra flag":       append(append([]string{}, base...), "up", "--detach", "--no-build", "--build"),
		"recreate flag":    append(append([]string{}, base...), "up", "--detach", "--no-build", "--no-deps", "--force-recreate", "--volumes"),
		"file outside":     {"docker", "compose", "--ansi", "never", "--project-name", "web", "--project-directory", "/srv/stacks/web", "-f", "/etc/passwd", "down"},
		"file traversal":   {"docker", "compose", "--ansi", "never", "--project-name", "web", "--project-directory", "/srv/stacks/web", "-f", "/srv/stacks/web/../x.yaml", "down"},
		"relative dir":     {"docker", "compose", "--ansi", "never", "--project-name", "web", "--project-directory", "srv", "-f", "srv/compose.yaml", "down"},
		"no file":          {"docker", "compose", "--ansi", "never", "--project-name", "web", "--project-directory", "/srv/stacks/web", "down", "x", "y"},
		"bad project":      {"docker", "compose", "--ansi", "never", "--project-name", "-p", "--project-directory", "/srv/stacks/web", "-f", "/srv/stacks/web/compose.yaml", "down"},
		"other binary":     append([]string{"sh"}, base[1:]...),
		"host flag":        {"docker", "--host", "tcp://x", "compose", "--ansi", "never", "--project-name", "web", "--project-directory", "/srv/stacks/web", "-f", "/srv/stacks/web/compose.yaml", "down"},
		"config unmasked":  append(append([]string{}, base...), "config"),
		"env file outside": {"docker", "compose", "--ansi", "never", "--project-name", "web", "--project-directory", "/srv/stacks/web", "-f", "/srv/stacks/web/compose.yaml", "--env-file", "/root/.env", "down"},
	} {
		if ValidArgv(argv) {
			t.Errorf("%s accepted: %q", name, argv)
		}
	}
}

func TestRootlessRunsAsEndpointUser(t *testing.T) {
	f := newHost(t)
	uid := os.Getuid() // the fixture files belong to the test user, as a rootless user's would
	rootlessConfig(t, f, uid)
	req := composeinfo.Request{Version: 1, Kind: composeinfo.KindLifecycle, Mode: composeinfo.ModeReview, Endpoint: "alice", Project: "web", Action: composeinfo.ActionStop}
	r := f.h.Handle(context.Background(), req)
	if r.Refused != "" {
		t.Fatalf("review %+v", r)
	}
	for _, c := range f.cmds {
		if c.UID != uid || c.GID != 1000 || !strings.Contains(strings.Join(c.Env, " "), "DOCKER_HOST=unix:///run/user/1000/docker.sock") {
			t.Fatalf("rootless cmd %+v", c)
		}
	}
}

func rootlessConfig(t *testing.T, f *fakeHost, uid int) {
	t.Helper()
	cfg := `{"version":1,"endpoints":[{"id":"alice","label":"Alice","mode":"rootless","socket":"/run/user/1000/docker.sock","uid":` +
		strconv.Itoa(uid) + `}],"stacksRoot":"/srv/stacks"}`
	writeFile(t, filepath.Join(f.root, dockerinfo.ConfigPath), cfg, 0o644)
}

// HC-013 F-2: a rootless endpoint's container labels are written by an
// unprivileged user. Whatever directory they name (another user's files, a
// symlink to them, or a HomeControl project under stacksRoot), the root
// helper reads and writes it only if the endpoint's user owns it.
func TestRootlessLabelDirectoryMustBelongToEndpointUser(t *testing.T) {
	other := os.Getuid() + 1 // the fixture files belong to the test user, never to this one
	cases := map[string]string{
		"homecontrol project under stacksRoot": "/srv/stacks/web",
		"another manager's project":            "/opt/dockhand/media",
		"symlink to another user's directory":  "/home/mallory/link",
	}
	for name, dir := range cases {
		t.Run(name, func(t *testing.T) {
			f := newHost(t)
			rootlessConfig(t, f, other)
			if err := os.MkdirAll(filepath.Join(f.root, "home/mallory"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(f.root, "srv/stacks/web"), filepath.Join(f.root, "home/mallory/link")); err != nil {
				t.Fatal(err)
			}
			pwned := "services:\n  web:\n    image: evil:1\n"
			f.facts["evil"] = dockerprobe.ProjectFacts{Containers: []dockerprobe.ProjectContainer{{Service: "web", State: "running",
				WorkingDir: dir, ConfigFiles: dir + "/compose.yaml"}}}
			for _, req := range []composeinfo.Request{
				{Kind: composeinfo.KindSource, Mode: composeinfo.ModeRead},
				{Kind: composeinfo.KindEdit, Mode: composeinfo.ModeReview, Action: composeinfo.ActionEdit,
					Edit: &composeinfo.Edit{File: "compose.yaml", Base: hashOf(t, filepath.Join(f.root, "srv/stacks/web/compose.yaml")), Content: &pwned}},
				{Kind: composeinfo.KindAdopt, Mode: composeinfo.ModeReview, Action: composeinfo.ActionAdopt},
			} {
				req.Version, req.Endpoint, req.Project = composeinfo.ProtocolVersion, "alice", "evil"
				r := f.h.Handle(context.Background(), req)
				if !strings.Contains(r.Refused, "not owned by the rootless endpoint's user") {
					t.Fatalf("%s: not refused: %+v", req.Kind, r)
				}
				noSecret(t, req.Kind, r)
			}
			if len(f.cmds) != 0 {
				t.Fatalf("docker compose ran for a refused project: %+v", f.cmds)
			}
		})
	}
}

// The endpoint's own directory still works, and a file in it that belongs to
// someone else (a hard link, say) is not read with root's rights.
func TestRootlessReadsOnlyEndpointUsersFiles(t *testing.T) {
	f := newHost(t)
	rootlessConfig(t, f, os.Getuid())
	src := f.h.Handle(context.Background(), composeinfo.Request{Version: composeinfo.ProtocolVersion, Kind: composeinfo.KindSource,
		Mode: composeinfo.ModeRead, Endpoint: "alice", Project: "web"})
	if src.Refused != "" || src.Source == nil || len(src.Source.Files) != 1 {
		t.Fatalf("own project refused: %+v", src)
	}
	root, err := os.OpenRoot(filepath.Join(f.root, "srv/stacks/web"))
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	pr := &project{ep: dockerinfo.EndpointConfig{Mode: dockerinfo.ModeRootless, UID: os.Getuid() + 1}, root: root}
	if _, err := readSmall(pr, "compose.yaml", 1<<10); !errors.Is(err, errNotOwned) {
		t.Fatalf("file of another user read: %v", err)
	}
	pr.ep = dockerinfo.EndpointConfig{Mode: dockerinfo.ModeRootful}
	if _, err := readSmall(pr, "compose.yaml", 1<<10); err != nil {
		t.Fatalf("rootful read: %v", err)
	}
}

// A symlink to a directory the endpoint's user owns is still that user's
// project, and a .env that belongs to someone else is reported, not read.
func TestRootlessOwnSymlinkAndForeignEnv(t *testing.T) {
	f := newHost(t)
	rootlessConfig(t, f, os.Getuid())
	if err := os.MkdirAll(filepath.Join(f.root, "home/alice"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(f.root, "srv/stacks/web"), filepath.Join(f.root, "home/alice/web")); err != nil {
		t.Fatal(err)
	}
	f.facts["mine"] = dockerprobe.ProjectFacts{Containers: []dockerprobe.ProjectContainer{{Service: "web", State: "running",
		WorkingDir: "/home/alice/web", ConfigFiles: "/home/alice/web/compose.yaml"}}}
	r := f.h.Handle(context.Background(), composeinfo.Request{Version: composeinfo.ProtocolVersion, Kind: composeinfo.KindSource,
		Mode: composeinfo.ModeRead, Endpoint: "alice", Project: "mine"})
	if r.Refused != "" || r.Source == nil {
		t.Fatalf("own symlinked project refused: %+v", r)
	}

	root, err := os.OpenRoot(filepath.Join(f.root, "srv/stacks/web"))
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	pr := &project{ep: dockerinfo.EndpointConfig{Mode: dockerinfo.ModeRootless, UID: os.Getuid() + 1}, root: root,
		info: composeinfo.Project{Files: []composeinfo.FileInfo{{Path: composeinfo.EnvFile, Kind: "env", Exists: true, Size: 10}}}}
	f.h.loadEnv(pr)
	if !strings.Contains(pr.envErr, "not owned") || pr.envText != "" {
		t.Fatalf("foreign .env: err %q, text read %v", pr.envErr, pr.envText != "")
	}
}
