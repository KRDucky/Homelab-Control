// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package dockerprobe

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"homelab-control/backend/internal/dockerinfo"
)

// Labelled fixtures: Engine API answers shaped like Docker 26/28 output, not
// captured from a real host.
const (
	idHC   = "1111111111111111111111111111111111111111111111111111111111111111"
	idDH   = "2222222222222222222222222222222222222222222222222222222222222222"
	idGit  = "3333333333333333333333333333333333333333333333333333333333333333"
	idLone = "4444444444444444444444444444444444444444444444444444444444444444"
	netID  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	netID2 = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

func ctr(id, name, project, service, wd, state string, mounts string) string {
	labels := `"SECRET_LABEL":"hunter2"`
	if project != "" {
		labels += fmt.Sprintf(`,"com.docker.compose.project":%q,"com.docker.compose.service":%q,"com.docker.compose.project.working_dir":%q,"com.docker.compose.project.config_files":%q`, project, service, wd, wd+"/compose.yaml")
	}
	return fmt.Sprintf(`{"Id":%q,"Names":["/%s"],"Image":"lscr.io/linuxserver/sonarr:4","ImageID":"sha256:%s","State":%q,"Status":"Up 2 hours (healthy)","Created":1700000000,"Command":"/init --password=hunter2","Labels":{%s},"Ports":[{"IP":"0.0.0.0","PrivatePort":8989,"PublicPort":8989,"Type":"tcp"}],"Mounts":[%s],"NetworkSettings":{"Networks":{"proxy":{"IPAddress":"172.18.0.2"}}}}`,
		id, name, strings.Repeat("c", 64), state, labels, mounts)
}

type fakeDaemon struct {
	mu       sync.Mutex
	paths    []string
	methods  []string
	override map[string]func(w http.ResponseWriter)
	rootless bool
	rows     string
}

func (f *fakeDaemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.paths = append(f.paths, r.URL.RequestURI())
	f.methods = append(f.methods, r.Method)
	ov := f.override[r.URL.Path]
	f.mu.Unlock()
	if ov != nil {
		ov(w)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.URL.Path == "/version":
		fmt.Fprint(w, `{"Version":"28.2.2","ApiVersion":"1.50","Os":"linux","Arch":"amd64"}`)
	case r.URL.Path == "/info":
		opts := `["name=apparmor","name=seccomp,profile=builtin"]`
		if f.rootless {
			opts = `["name=seccomp,profile=builtin","name=rootless","name=cgroupns"]`
		}
		fmt.Fprintf(w, `{"SecurityOptions":%s,"HttpProxy":"http://user:pw@proxy","RegistryConfig":{"x":1}}`, opts)
	case r.URL.Path == "/containers/json":
		fmt.Fprint(w, f.rows)
	case r.URL.Path == "/images/json":
		fmt.Fprintf(w, `[{"Id":"sha256:%s","RepoTags":["lscr.io/linuxserver/sonarr:4"],"RepoDigests":["lscr.io/linuxserver/sonarr@sha256:%s"],"Size":200000000,"Created":1700000000},{"Id":"sha256:%s","RepoTags":["<none>:<none>"],"RepoDigests":[],"Size":5,"Created":1}]`, strings.Repeat("c", 64), strings.Repeat("d", 64), strings.Repeat("e", 64))
	case r.URL.Path == "/volumes":
		fmt.Fprintf(w, `{"Volumes":[{"Name":"media_db","Driver":"local","Scope":"local","Mountpoint":"/var/lib/docker/volumes/media_db/_data","Labels":{"com.docker.compose.project":"media"}},{"Name":%q,"Driver":"local","Scope":"local","Labels":{"com.docker.volume.anonymous":""}}],"Warnings":null}`, strings.Repeat("f", 64))
	case r.URL.Path == "/networks":
		fmt.Fprintf(w, `[{"Name":"bridge","Id":%q,"Driver":"bridge","Scope":"local","IPAM":{"Config":[{"Subnet":"172.17.0.0/16","Gateway":"172.17.0.1"}]}},{"Name":"proxy","Id":%q,"Driver":"bridge","Scope":"local","Labels":{},"IPAM":{"Config":[{"Subnet":"172.18.0.0/16","Gateway":"172.18.0.1"}]}}]`, netID, netID2)
	case strings.HasPrefix(r.URL.Path, "/containers/") && strings.HasSuffix(r.URL.Path, "/json"):
		fmt.Fprint(w, `{"Config":{"Env":["PUID=1000","PGID=1000","TZ=America/Chicago","DB_PASSWORD=hunter2","UMASK=002","PATH=/usr/bin"]}}`)
	default:
		w.WriteHeader(404)
		fmt.Fprint(w, `{"message":"secret daemon detail"}`)
	}
}

// shortRoot returns a fixture root short enough for Unix socket paths.
func shortRoot(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("/tmp", "hcdp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}

func serve(t *testing.T, sock string, h http.Handler) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(sock), 0o755); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sock, 0o660); err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
}

func writeFile(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func setup(t *testing.T, rows string) (*Probe, *fakeDaemon, string) {
	root := shortRoot(t)
	f := &fakeDaemon{rows: rows, override: map[string]func(http.ResponseWriter){}}
	serve(t, filepath.Join(root, "var/run/docker.sock"), f)
	return &Probe{Root: root, SocketUID: os.Getuid()}, f, root
}

func fourProjects() string {
	return "[" + strings.Join([]string{
		ctr(idHC, "sonarr", "media", "sonarr", "/srv/stacks/media", "running", `{"Type":"bind","Source":"/srv/appdata/sonarr","Destination":"/config","RW":true},{"Type":"volume","Name":"media_db","Source":"/var/lib/docker/volumes/media_db/_data","Destination":"/db","RW":true}`),
		ctr(idDH, "jellyfin", "watch", "jellyfin", "/containers/compose/dockhand/watch", "exited", `{"Type":"bind","Source":"/srv/appdata/jellyfin","Destination":"/config","RW":true}`),
		ctr(idGit, "app", "gitproj", "app", "/opt/gitproj", "running", ""),
		ctr(idLone, "lonely", "", "", "", "running", ""),
	}, ",") + "]"
}

func TestDefaultConfigEndpoint(t *testing.T) {
	p, _, _ := setup(t, "[]")
	res := p.Run(context.Background(), dockerinfo.ProbeRequest{Version: 1, Op: dockerinfo.OpEndpoints})
	if res.Unavailable != "" || res.ConfigSource != "default" || len(res.Endpoints) != 1 {
		t.Fatalf("%+v", res)
	}
	e := res.Endpoints[0]
	if e.ID != "system" || e.Mode != dockerinfo.ModeRootful || !e.Reachable || e.Engine == nil || e.Engine.Version != "28.2.2" || e.Engine.Rootless || e.Reason != "" {
		t.Fatalf("%+v %+v", e, e.Engine)
	}
	b, _ := json.Marshal(res)
	if strings.Contains(string(b), "docker.sock") || strings.Contains(string(b), "proxy") {
		t.Fatalf("socket path or daemon configuration leaked: %s", b)
	}
}

func TestInventoryClassifiesAndRedacts(t *testing.T) {
	p, f, root := setup(t, fourProjects())
	writeFile(t, filepath.Join(root, dockerinfo.ConfigPath), `{"version":1,"endpoints":[{"id":"system","label":"System Docker","mode":"rootful","socket":"/var/run/docker.sock"}],"stacksRoot":"/srv/stacks","managers":[{"kind":"dockhand","root":"/containers/compose/dockhand"}]}`, 0o644)
	writeFile(t, filepath.Join(root, "srv/stacks/media", dockerinfo.HomeControlMarker), `{}`, 0o644)
	if err := os.MkdirAll(filepath.Join(root, "opt/gitproj/.git"), 0o755); err != nil {
		t.Fatal(err)
	}
	res := p.Run(context.Background(), dockerinfo.ProbeRequest{Version: 1, Op: dockerinfo.OpInventory, Endpoint: "system"})
	if res.Unavailable != "" || res.Inventory == nil {
		t.Fatalf("%+v", res)
	}
	inv := *res.Inventory
	if err := dockerinfo.ValidateInventory(inv); err != nil {
		t.Fatal(err)
	}
	owners := map[string]string{}
	for _, pr := range inv.Projects {
		owners[pr.Name] = pr.Owner
		if pr.AdoptionRequired != (pr.Owner != dockerinfo.OwnerHomeControl) {
			t.Fatalf("adoption flag %+v", pr)
		}
	}
	want := map[string]string{"media": "homecontrol", "watch": "dockhand", "gitproj": "git"}
	for k, v := range want {
		if owners[k] != v {
			t.Fatalf("owner %s = %q, want %q (%v)", k, owners[k], v, owners)
		}
	}
	if len(inv.Containers) != 4 || len(inv.Images) != 2 || len(inv.Volumes) != 2 || len(inv.Networks) != 2 {
		t.Fatalf("counts %d %d %d %d", len(inv.Containers), len(inv.Images), len(inv.Volumes), len(inv.Networks))
	}
	if inv.Containers[2].Health != "healthy" || inv.Images[0].Containers != 4 || !inv.Images[1].Dangling {
		t.Fatalf("details: %+v %+v", inv.Containers[2], inv.Images)
	}
	if !inv.Volumes[0].Anonymous || inv.Volumes[1].Project != "media" || inv.Volumes[1].Containers != 1 {
		t.Fatalf("volumes %+v", inv.Volumes)
	}
	if !inv.Networks[0].Builtin || !inv.Networks[1].ProxyLike || inv.Networks[1].Containers != 4 {
		t.Fatalf("networks %+v", inv.Networks)
	}
	b, _ := json.Marshal(inv)
	for _, leak := range []string{"hunter2", "SECRET_LABEL", "/var/lib/docker/volumes", "--password", "172.18.0.2"} {
		if strings.Contains(string(b), leak) {
			t.Fatalf("leaked %q: %s", leak, b)
		}
	}
	for i, m := range f.methods {
		if m != http.MethodGet {
			t.Fatalf("non-GET %s %s", m, f.paths[i])
		}
	}
	for _, pth := range f.paths {
		if strings.HasPrefix(pth, "/containers/") && strings.HasSuffix(pth, "/json") && !strings.HasPrefix(pth, "/containers/json") {
			t.Fatalf("inventory must not inspect containers: %s", pth)
		}
	}
}

func TestUnknownEndpointAndBadConfig(t *testing.T) {
	p, _, root := setup(t, "[]")
	res := p.Run(context.Background(), dockerinfo.ProbeRequest{Version: 1, Op: dockerinfo.OpInventory, Endpoint: "nope"})
	if !strings.Contains(res.Unavailable, "no Docker endpoint") {
		t.Fatalf("%+v", res)
	}
	cfg := filepath.Join(root, dockerinfo.ConfigPath)
	writeFile(t, cfg, `{"version":1,"endpoints":[{"id":"system","label":"x","mode":"rootful","socket":"/var/run/docker.sock"}]}`, 0o664)
	if res := p.Run(context.Background(), dockerinfo.ProbeRequest{Version: 1, Op: dockerinfo.OpEndpoints}); !strings.Contains(res.Unavailable, "not group or world writable") {
		t.Fatalf("group-writable config accepted: %+v", res)
	}
	writeFile(t, cfg, `{"version":1,"endpoints":[{"id":"system","label":"x","mode":"rootful","socket":"relative.sock"}]}`, 0o644)
	if res := p.Run(context.Background(), dockerinfo.ProbeRequest{Version: 1, Op: dockerinfo.OpEndpoints}); !strings.Contains(res.Unavailable, "clean absolute") {
		t.Fatalf("relative socket accepted: %+v", res)
	}
	os.Remove(cfg)
	if err := os.Symlink("/etc/passwd", cfg); err != nil {
		t.Fatal(err)
	}
	if res := p.Run(context.Background(), dockerinfo.ProbeRequest{Version: 1, Op: dockerinfo.OpEndpoints}); res.Unavailable == "" {
		t.Fatalf("symlinked config accepted: %+v", res)
	}
}

func TestSocketProblems(t *testing.T) {
	root := shortRoot(t)
	p := &Probe{Root: root, SocketUID: os.Getuid()}
	res := p.Run(context.Background(), dockerinfo.ProbeRequest{Version: 1, Op: dockerinfo.OpEndpoints})
	if e := res.Endpoints[0]; e.Reachable || !strings.Contains(e.Reason, "does not exist") {
		t.Fatalf("missing socket: %+v", e)
	}
	sock := filepath.Join(root, "var/run/docker.sock")
	serve(t, sock, &fakeDaemon{rows: "[]"})
	os.Chmod(sock, 0o666)
	res = p.Run(context.Background(), dockerinfo.ProbeRequest{Version: 1, Op: dockerinfo.OpEndpoints})
	if e := res.Endpoints[0]; e.Reachable || !strings.Contains(e.Reason, "world-writable") {
		t.Fatalf("world-writable socket used: %+v", e)
	}
	os.Chmod(sock, 0o660)
	p.SocketUID = os.Getuid() + 1
	res = p.Run(context.Background(), dockerinfo.ProbeRequest{Version: 1, Op: dockerinfo.OpEndpoints})
	if e := res.Endpoints[0]; e.Reachable || !strings.Contains(e.Reason, "expected account") {
		t.Fatalf("foreign-owned socket used: %+v", e)
	}
}

func TestDaemonErrorsAreNotEchoed(t *testing.T) {
	p, f, _ := setup(t, "[]")
	f.override["/containers/json"] = func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(500)
		fmt.Fprint(w, `{"message":"secret daemon detail"}`)
	}
	res := p.Run(context.Background(), dockerinfo.ProbeRequest{Version: 1, Op: dockerinfo.OpInventory, Endpoint: "system"})
	if !strings.Contains(res.Unavailable, "answered 500") || strings.Contains(res.Unavailable, "secret") {
		t.Fatalf("%+v", res)
	}
	f.override["/containers/json"] = func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `[{"Id":`)
	}
	if res := p.Run(context.Background(), dockerinfo.ProbeRequest{Version: 1, Op: dockerinfo.OpInventory, Endpoint: "system"}); !strings.Contains(res.Unavailable, "not valid JSON") {
		t.Fatalf("%+v", res)
	}
	old := maxBody
	maxBody = 64
	defer func() { maxBody = old }()
	f.override["/containers/json"] = func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, "["+strings.Repeat(" ", 200)+"]")
	}
	if res := p.Run(context.Background(), dockerinfo.ProbeRequest{Version: 1, Op: dockerinfo.OpInventory, Endpoint: "system"}); !strings.Contains(res.Unavailable, "too large") {
		t.Fatalf("%+v", res)
	}
}

func TestRootlessEndpoint(t *testing.T) {
	root := shortRoot(t)
	uid := os.Getuid()
	sock := filepath.Join(root, fmt.Sprintf("run/user/%d/docker.sock", uid))
	serve(t, sock, &fakeDaemon{rows: "[]", rootless: true})
	writeFile(t, filepath.Join(root, dockerinfo.ConfigPath), fmt.Sprintf(`{"version":1,"endpoints":[{"id":"alice","label":"Alice rootless","mode":"rootless","uid":%d,"socket":"/run/user/%d/docker.sock"}]}`, uid, uid), 0o644)
	p := &Probe{Root: root, SocketUID: uid}
	res := p.Run(context.Background(), dockerinfo.ProbeRequest{Version: 1, Op: dockerinfo.OpEndpoints})
	e := res.Endpoints[0]
	if !e.Reachable || e.Engine == nil || !e.Engine.Rootless || e.Reason != "" || e.UID == nil || *e.UID != uid {
		t.Fatalf("%+v", e)
	}
}

func TestInfoFailureIsNotAModeMismatch(t *testing.T) {
	root := shortRoot(t)
	uid := os.Getuid()
	f := &fakeDaemon{rows: "[]", override: map[string]func(http.ResponseWriter){"/info": func(w http.ResponseWriter) { w.WriteHeader(500) }}}
	serve(t, filepath.Join(root, fmt.Sprintf("run/user/%d/docker.sock", uid)), f)
	writeFile(t, filepath.Join(root, dockerinfo.ConfigPath), fmt.Sprintf(`{"version":1,"endpoints":[{"id":"alice","label":"A","mode":"rootless","uid":%d,"socket":"/run/user/%d/docker.sock"}]}`, uid, uid), 0o644)
	p := &Probe{Root: root, SocketUID: uid}
	e := p.Run(context.Background(), dockerinfo.ProbeRequest{Version: 1, Op: dockerinfo.OpEndpoints}).Endpoints[0]
	if !e.Reachable || strings.Contains(e.Reason, "does not report rootless") || !strings.Contains(e.Reason, "could not be checked") {
		t.Fatalf("%+v", e)
	}
}

func TestDetectSuggestions(t *testing.T) {
	p, _, root := setup(t, fourProjects())
	for _, f := range []string{"usr/bin/dockerd", "usr/bin/docker"} {
		writeFile(t, filepath.Join(root, f), "", 0o755)
	}
	writeFile(t, filepath.Join(root, "etc/os-release"), "NAME=\"Ubuntu\"\nID=ubuntu\n", 0o644)
	writeFile(t, filepath.Join(root, "etc/timezone"), "Europe/Berlin\n", 0o644)
	serve(t, filepath.Join(root, "run/user/1234/docker.sock"), &fakeDaemon{rows: "[]"})
	res := p.Run(context.Background(), dockerinfo.ProbeRequest{Version: 1, Op: dockerinfo.OpDetect})
	if res.Detect == nil {
		t.Fatalf("%+v", res)
	}
	d := *res.Detect
	if err := dockerinfo.ValidateDetect(d); err != nil {
		t.Fatal(err)
	}
	if !d.Tools.Engine || !d.Tools.CLI || d.Tools.ComposePlugin || strings.Join(d.InstallPackages, ",") != "docker-compose-v2" {
		t.Fatalf("tools %+v %v", d.Tools, d.InstallPackages)
	}
	if d.HostTimezone != "Europe/Berlin" || d.Distro != "ubuntu" {
		t.Fatalf("%q %q", d.HostTimezone, d.Distro)
	}
	if len(d.UnconfiguredRootless) != 1 || d.UnconfiguredRootless[0] != 1234 {
		t.Fatalf("rootless %v", d.UnconfiguredRootless)
	}
	s := d.Suggestions
	if s.AppdataRoot == nil || s.AppdataRoot.Path != "/srv/appdata" || s.AppdataRoot.Count != 2 || s.AppdataRoot.Confidence != "likely" {
		t.Fatalf("appdata %+v", s.AppdataRoot)
	}
	if s.PUID == nil || s.PUID.Value != "1000" || s.PUID.Total != 4 || s.TZ == nil || s.TZ.Value != "America/Chicago" || s.UMASK == nil || s.UMASK.Value != "002" {
		t.Fatalf("env %+v %+v %+v", s.PUID, s.TZ, s.UMASK)
	}
	if strings.Join(s.ProxyNetworks, ",") != "proxy" || len(d.Projects) != 3 || d.Projects[0].Endpoint != "system" {
		t.Fatalf("%v %+v", s.ProxyNetworks, d.Projects)
	}
	b, _ := json.Marshal(d)
	if strings.Contains(string(b), "hunter2") || strings.Contains(string(b), "DB_PASSWORD") {
		t.Fatalf("env leaked: %s", b)
	}
}

func TestContainerBound(t *testing.T) {
	var rows []string
	for i := 0; i < dockerinfo.MaxContainers+5; i++ {
		rows = append(rows, ctr(fmt.Sprintf("%064x", i+1), fmt.Sprintf("c%04d", i), "", "", "", "running", ""))
	}
	p, _, _ := setup(t, "["+strings.Join(rows, ",")+"]")
	res := p.Run(context.Background(), dockerinfo.ProbeRequest{Version: 1, Op: dockerinfo.OpInventory, Endpoint: "system"})
	if res.Inventory == nil || !res.Inventory.Truncated || len(res.Inventory.Containers) != dockerinfo.MaxContainers {
		t.Fatalf("%v", res.Unavailable)
	}
}
