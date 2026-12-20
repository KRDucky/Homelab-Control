// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

// Package dockerprobe is the hc-docker-probe helper (M12-1). It is the only
// Homelab Control code that opens a Docker socket. It reads the root-owned
// endpoint configuration, sends a fixed set of GET requests to the Docker
// Engine API over each configured Unix socket, and returns a redacted,
// bounded model (dockerinfo). It never sends a write request, never reads
// container environment except PUID, PGID, TZ and UMASK for onboarding
// suggestions, and never returns Docker's own error bodies.
package dockerprobe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"homelab-control/backend/internal/dockerinfo"
)

// Timeouts. The broker allows the helper OpTimeout per call.
const (
	requestTimeout = 8 * time.Second
	OpTimeout      = 30 * time.Second
	maxConfig      = 64 << 10
	maxInspect     = 200
)

// maxBody caps one Engine API answer (a variable for tests).
var maxBody int64 = 16 << 20

// Probe runs helper operations. Root prefixes every host path (tests use a
// fixture tree; production uses "/"). SocketUID is the uid a rootful socket
// must be owned by (0 in production).
type Probe struct {
	Root      string
	SocketUID int
}

// New returns the production probe.
func New() *Probe { return &Probe{Root: "/", SocketUID: 0} }

func (p *Probe) path(abs string) string {
	if p.Root == "" || p.Root == "/" {
		return abs
	}
	return filepath.Join(p.Root, abs)
}

// Run answers one request. Failures become Unavailable, never an error body.
func (p *Probe) Run(ctx context.Context, req dockerinfo.ProbeRequest) dockerinfo.ProbeResult {
	res := dockerinfo.ProbeResult{Version: dockerinfo.ProbeVersion}
	ctx, cancel := context.WithTimeout(ctx, OpTimeout)
	defer cancel()
	cfg, src, err := p.LoadConfig()
	if err != nil {
		res.Unavailable = err.Error()
		return res
	}
	switch req.Op {
	case dockerinfo.OpEndpoints:
		res.ConfigSource = src
		res.Endpoints = []dockerinfo.EndpointStatus{}
		for _, e := range cfg.Endpoints {
			st, _ := p.status(ctx, e)
			res.Endpoints = append(res.Endpoints, st)
		}
	case dockerinfo.OpInventory:
		e, ok := cfg.Endpoint(req.Endpoint)
		if !ok {
			res.Unavailable = "no Docker endpoint with id " + req.Endpoint + " is configured"
			res.NotFound = true
			return res
		}
		inv, err := p.inventory(ctx, cfg, e)
		if err != nil {
			res.Unavailable = err.Error()
			return res
		}
		res.Inventory = inv
	case dockerinfo.OpDetect:
		d := p.detect(ctx, cfg)
		res.Detect = &d
	default:
		res.Unavailable = "unknown operation"
	}
	return res
}

// LoadConfig reads docker.json: root-owned, not group or world writable, no
// symlink, bounded. A missing file means the default single rootful
// endpoint; any other problem fails closed.
func (p *Probe) LoadConfig() (dockerinfo.Config, string, error) {
	f, err := os.OpenFile(p.path(dockerinfo.ConfigPath), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if errors.Is(err, os.ErrNotExist) {
		return dockerinfo.DefaultConfig(), "default", nil
	}
	if err != nil {
		return dockerinfo.Config{}, "", errors.New("the Docker endpoint configuration (docker.json) cannot be opened")
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0o022 != 0 {
		return dockerinfo.Config{}, "", errors.New("docker.json must be a regular file that is not group or world writable")
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != p.SocketUID {
		return dockerinfo.Config{}, "", errors.New("docker.json must be owned by root")
	}
	b, err := io.ReadAll(io.LimitReader(f, maxConfig+1))
	if err != nil || len(b) > maxConfig {
		return dockerinfo.Config{}, "", errors.New("docker.json is unreadable or larger than 64 KiB")
	}
	c, err := dockerinfo.ParseConfig(b)
	if err != nil {
		return dockerinfo.Config{}, "", err
	}
	return c, "file", nil
}

// client is a GET-only Engine API client bound to one verified socket.
type client struct {
	hc *http.Client
}

var errSocket = errors.New("socket")

// verifySocket checks the socket is a socket owned by the expected uid and
// not world-writable.
func (p *Probe) verifySocket(e dockerinfo.EndpointConfig) (string, error) {
	path := p.path(e.Socket)
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("%w: the Docker socket does not exist (is the daemon running?)", errSocket)
	}
	if err != nil {
		return "", fmt.Errorf("%w: the Docker socket cannot be inspected", errSocket)
	}
	if fi.Mode()&os.ModeSocket == 0 {
		return "", fmt.Errorf("%w: the configured socket path is not a socket", errSocket)
	}
	want := p.SocketUID
	if e.Mode == dockerinfo.ModeRootless {
		want = e.UID
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != want {
		return "", fmt.Errorf("%w: the Docker socket is not owned by the expected account", errSocket)
	}
	if fi.Mode().Perm()&0o002 != 0 {
		return "", fmt.Errorf("%w: the Docker socket is world-writable; refusing to use it", errSocket)
	}
	return path, nil
}

func (p *Probe) newClient(e dockerinfo.EndpointConfig) (*client, error) {
	sock, err := p.verifySocket(e)
	if err != nil {
		return nil, err
	}
	tr := &http.Transport{
		Proxy:                  nil,
		MaxConnsPerHost:        1,
		MaxResponseHeaderBytes: 16 << 10,
		ResponseHeaderTimeout:  requestTimeout,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "unix", sock)
		},
	}
	return &client{hc: &http.Client{Transport: tr, Timeout: requestTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

func (c *client) close() { c.hc.CloseIdleConnections() }

// allowedGET is the fixed allowlist of Engine API paths. Container inspect is
// the only parameterised path and takes a validated 64-hex id.
var (
	allowedGET = map[string]bool{
		"/version":                          true,
		"/info":                             true,
		"/containers/json?all=1&size=false": true,
		"/images/json":                      true,
		"/volumes":                          true,
		"/networks":                         true,
	}
	inspectRE = regexp.MustCompile(`^/containers/[a-f0-9]{64}/json$`)
)

var errEngine = errors.New("engine")

func (c *client) get(ctx context.Context, path string, out any) error {
	if !allowedGET[path] && !inspectRE.MatchString(path) {
		return fmt.Errorf("%w: path not allowed", errEngine)
	}
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker"+path, nil)
	if err != nil {
		return errEngine
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.hc.Do(req)
	if err != nil {
		if errors.Is(err, syscall.EACCES) || strings.Contains(err.Error(), "permission denied") {
			return fmt.Errorf("%w: permission denied on the Docker socket", errEngine)
		}
		return fmt.Errorf("%w: the Docker daemon did not answer", errEngine)
	}
	defer resp.Body.Close()
	media, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if resp.StatusCode != http.StatusOK || media != "application/json" {
		return fmt.Errorf("%w: the Docker daemon answered %d", errEngine, resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil || int64(len(b)) > maxBody {
		return fmt.Errorf("%w: the Docker answer is too large or truncated", errEngine)
	}
	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("%w: the Docker answer is not valid JSON", errEngine)
	}
	return nil
}

func uidPtr(e dockerinfo.EndpointConfig) *int {
	if e.Mode != dockerinfo.ModeRootless {
		return nil
	}
	u := e.UID
	return &u
}

// status pings one endpoint with /version and /info.
func (p *Probe) status(ctx context.Context, e dockerinfo.EndpointConfig) (dockerinfo.EndpointStatus, *client) {
	st := dockerinfo.EndpointStatus{ID: e.ID, Label: e.Label, Mode: e.Mode, UID: uidPtr(e)}
	c, err := p.newClient(e)
	if err != nil {
		st.Reason = reason(err)
		return st, nil
	}
	var v struct {
		Version, ApiVersion, Os, Arch string
	}
	if err := c.get(ctx, "/version", &v); err != nil {
		c.close()
		st.Reason = reason(err)
		return st, nil
	}
	var info struct{ SecurityOptions []string }
	infoErr := c.get(ctx, "/info", &info)
	rootless := false
	for _, o := range info.SecurityOptions {
		if strings.Contains(o, "name=rootless") {
			rootless = true
		}
	}
	st.Reachable = true
	st.Engine = &dockerinfo.EngineInfo{Version: clip(v.Version, 64), APIVersion: clip(v.ApiVersion, 16), OS: clip(v.Os, 32), Arch: clip(v.Arch, 32), Rootless: rootless}
	switch {
	case infoErr != nil:
		st.Reason = "the daemon answered /version but not /info; rootless mode could not be checked"
	case e.Mode == dockerinfo.ModeRootless && !rootless:
		st.Reason = "configured as rootless, but the daemon does not report rootless mode"
	case e.Mode == dockerinfo.ModeRootful && rootless:
		st.Reason = "configured as rootful, but the daemon reports rootless mode"
	}
	return st, c
}

func reason(err error) string {
	s := err.Error()
	if i := strings.Index(s, ": "); i >= 0 && (errors.Is(err, errSocket) || errors.Is(err, errEngine)) {
		return s[i+2:]
	}
	return "the Docker daemon is unavailable"
}

func clip(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	if len(s) > n {
		return s[:n]
	}
	return s
}

// Engine API shapes (only the fields used).
type apiContainer struct {
	ID      string `json:"Id"`
	Names   []string
	Image   string
	ImageID string
	State   string
	Status  string
	Created int64
	Labels  map[string]string
	Ports   []struct {
		IP          string
		PrivatePort int
		PublicPort  int
		Type        string
	}
	Mounts []struct {
		Type        string
		Name        string
		Source      string
		Destination string
		RW          bool
	}
	NetworkSettings struct {
		Networks map[string]json.RawMessage
	}
}

type apiImage struct {
	ID          string `json:"Id"`
	RepoTags    []string
	RepoDigests []string
	Size        int64
	Created     int64
}

type apiVolume struct {
	Name      string
	Driver    string
	Scope     string
	CreatedAt string
	Labels    map[string]string
}

type apiNetwork struct {
	Name     string
	ID       string `json:"Id"`
	Driver   string
	Scope    string
	Internal bool
	Labels   map[string]string
	IPAM     struct {
		Config []struct{ Subnet, Gateway string }
	}
}

const (
	labelProject    = "com.docker.compose.project"
	labelService    = "com.docker.compose.service"
	labelWorkingDir = "com.docker.compose.project.working_dir"
	labelConfig     = "com.docker.compose.project.config_files"
	labelAnonymous  = "com.docker.volume.anonymous"
)

var hex64 = regexp.MustCompile(`^[a-f0-9]{64}$`)

func (p *Probe) facts() dockerinfo.Facts {
	return dockerinfo.Facts{
		HasMarker: func(dir string) bool {
			fi, err := os.Lstat(p.path(filepath.Join(dir, dockerinfo.HomeControlMarker)))
			return err == nil && fi.Mode().IsRegular()
		},
		HasGit: func(dir string) bool {
			fi, err := os.Lstat(p.path(filepath.Join(dir, ".git")))
			return err == nil && (fi.IsDir() || fi.Mode().IsRegular())
		},
	}
}

// containerList reads all containers of one endpoint.
func (c *client) containerList(ctx context.Context) ([]apiContainer, error) {
	var rows []apiContainer
	if err := c.get(ctx, "/containers/json?all=1&size=false", &rows); err != nil {
		return nil, err
	}
	return rows, nil
}

func (p *Probe) inventory(ctx context.Context, cfg dockerinfo.Config, e dockerinfo.EndpointConfig) (*dockerinfo.Inventory, error) {
	st, c := p.status(ctx, e)
	if c == nil {
		return nil, errors.New(st.Reason)
	}
	defer c.close()
	rows, err := c.containerList(ctx)
	if err != nil {
		return nil, errors.New(reason(err))
	}
	var images []apiImage
	var vols struct{ Volumes []apiVolume }
	var nets []apiNetwork
	if err := c.get(ctx, "/images/json", &images); err != nil {
		return nil, errors.New(reason(err))
	}
	if err := c.get(ctx, "/volumes", &vols); err != nil {
		return nil, errors.New(reason(err))
	}
	if err := c.get(ctx, "/networks", &nets); err != nil {
		return nil, errors.New(reason(err))
	}
	inv := Build(st, cfg, p.facts(), rows, images, vols.Volumes, nets)
	p.markAdoptions(e.ID, inv.Projects)
	return &inv, nil
}

// Build turns Engine API answers into the redacted inventory. Exported for
// tests and kept free of I/O except the classification facts.
func Build(st dockerinfo.EndpointStatus, cfg dockerinfo.Config, f dockerinfo.Facts, rows []apiContainer, images []apiImage, vols []apiVolume, nets []apiNetwork) dockerinfo.Inventory {
	inv := dockerinfo.Inventory{Endpoint: st, Projects: []dockerinfo.Project{}, Containers: []dockerinfo.Container{}, Images: []dockerinfo.Image{}, Volumes: []dockerinfo.Volume{}, Networks: []dockerinfo.Network{}}
	imageUse := map[string]int{}
	volUse := map[string]int{}
	netUse := map[string]int{}
	type proj struct {
		p        dockerinfo.Project
		services map[string]bool
		configs  map[string]bool
	}
	projects := map[string]*proj{}
	sort.Slice(rows, func(i, j int) bool { return firstName(rows[i]) < firstName(rows[j]) })
	for _, r := range rows {
		name := firstName(r)
		if !hex64.MatchString(r.ID) || !dockerinfo.ValidName(name) || !dockerinfo.ValidState(r.State) {
			continue
		}
		if len(inv.Containers) >= dockerinfo.MaxContainers {
			inv.Truncated = true
			break
		}
		ct := dockerinfo.Container{ID: r.ID, Name: name, Image: clip(r.Image, dockerinfo.MaxString), ImageID: clip(r.ImageID, 80), State: r.State, Status: clip(r.Status, 128), Health: health(r.Status), Created: r.Created, Ports: []dockerinfo.Port{}, Mounts: []dockerinfo.Mount{}, Networks: []string{}}
		imageUse[r.ImageID]++
		for _, pt := range r.Ports {
			if len(ct.Ports) >= dockerinfo.MaxPorts {
				break
			}
			if pt.PrivatePort < 1 || pt.PrivatePort > 65535 || pt.PublicPort < 0 || pt.PublicPort > 65535 || (pt.Type != "tcp" && pt.Type != "udp" && pt.Type != "sctp") {
				continue
			}
			ip := ""
			if net.ParseIP(pt.IP) != nil {
				ip = pt.IP
			}
			ct.Ports = append(ct.Ports, dockerinfo.Port{Private: pt.PrivatePort, Public: pt.PublicPort, Proto: pt.Type, IP: ip})
		}
		for _, m := range r.Mounts {
			if len(ct.Mounts) >= dockerinfo.MaxMounts {
				break
			}
			mt := dockerinfo.Mount{Type: clip(m.Type, 16), Destination: clip(m.Destination, dockerinfo.MaxString), RW: m.RW}
			switch m.Type {
			case "bind":
				mt.Source = clip(m.Source, dockerinfo.MaxString)
			case "volume":
				mt.Name = clip(m.Name, dockerinfo.MaxString)
				volUse[m.Name]++
			}
			ct.Mounts = append(ct.Mounts, mt)
		}
		for n := range r.NetworkSettings.Networks {
			if dockerinfo.ValidName(n) && len(ct.Networks) < dockerinfo.MaxListItems {
				ct.Networks = append(ct.Networks, n)
				netUse[n]++
			}
		}
		sort.Strings(ct.Networks)
		if pn := r.Labels[labelProject]; dockerinfo.ValidName(pn) {
			ct.Project = pn
			if sv := r.Labels[labelService]; dockerinfo.ValidName(sv) {
				ct.Service = sv
			}
			pr := projects[pn]
			if pr == nil {
				if len(projects) >= dockerinfo.MaxProjects {
					inv.Truncated = true
				} else {
					wd := r.Labels[labelWorkingDir]
					pr = &proj{p: dockerinfo.Project{Name: pn, WorkingDir: clip(wd, dockerinfo.MaxString)}, services: map[string]bool{}, configs: map[string]bool{}}
					projects[pn] = pr
				}
			}
			if pr != nil {
				pr.p.Containers++
				if r.State == "running" {
					pr.p.Running++
				}
				if ct.Service != "" {
					pr.services[ct.Service] = true
				}
				for _, cf := range strings.Split(r.Labels[labelConfig], ",") {
					if cf = strings.TrimSpace(cf); cf != "" && len(pr.configs) < dockerinfo.MaxListItems {
						pr.configs[clip(cf, dockerinfo.MaxString)] = true
					}
				}
			}
		}
		inv.Containers = append(inv.Containers, ct)
	}
	names := make([]string, 0, len(projects))
	for n := range projects {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		pr := projects[n]
		pr.p.Owner, pr.p.Evidence = dockerinfo.Classify(pr.p.WorkingDir, cfg, f)
		pr.p.AdoptionRequired = pr.p.Owner != dockerinfo.OwnerHomeControl
		pr.p.Services = sortedKeys(pr.services)
		pr.p.ConfigFiles = sortedKeys(pr.configs)
		inv.Projects = append(inv.Projects, pr.p)
	}
	sort.Slice(images, func(i, j int) bool { return images[i].ID < images[j].ID })
	for _, im := range images {
		if !strings.HasPrefix(im.ID, "sha256:") || len(im.ID) > 80 {
			continue
		}
		if len(inv.Images) >= dockerinfo.MaxImages {
			inv.Truncated = true
			break
		}
		tags := []string{}
		for _, t := range im.RepoTags {
			if t != "<none>:<none>" && len(tags) < dockerinfo.MaxListItems {
				tags = append(tags, clip(t, dockerinfo.MaxString))
			}
		}
		digests := []string{}
		for _, d := range im.RepoDigests {
			if d != "<none>@<none>" && len(digests) < dockerinfo.MaxListItems {
				digests = append(digests, clip(d, dockerinfo.MaxString))
			}
		}
		inv.Images = append(inv.Images, dockerinfo.Image{ID: im.ID, Tags: tags, Digests: digests, Size: im.Size, Created: im.Created, Containers: imageUse[im.ID], Dangling: len(tags) == 0})
	}
	sort.Slice(vols, func(i, j int) bool { return vols[i].Name < vols[j].Name })
	for _, v := range vols {
		if v.Name == "" || len(v.Name) > dockerinfo.MaxString {
			continue
		}
		if len(inv.Volumes) >= dockerinfo.MaxVolumes {
			inv.Truncated = true
			break
		}
		vol := dockerinfo.Volume{Name: v.Name, Driver: clip(v.Driver, 64), Scope: clip(v.Scope, 16), CreatedAt: clip(v.CreatedAt, 40), Containers: volUse[v.Name]}
		if pn := v.Labels[labelProject]; dockerinfo.ValidName(pn) {
			vol.Project = pn
		}
		_, anon := v.Labels[labelAnonymous]
		vol.Anonymous = anon || (hex64.MatchString(v.Name) && vol.Project == "")
		inv.Volumes = append(inv.Volumes, vol)
	}
	sort.Slice(nets, func(i, j int) bool { return nets[i].Name < nets[j].Name })
	for _, n := range nets {
		if !dockerinfo.ValidName(n.Name) || !hex64.MatchString(n.ID) {
			continue
		}
		if len(inv.Networks) >= dockerinfo.MaxNetworks {
			inv.Truncated = true
			break
		}
		nw := dockerinfo.Network{ID: n.ID, Name: n.Name, Driver: clip(n.Driver, 32), Scope: clip(n.Scope, 16), Internal: n.Internal, Subnets: []string{}, Gateways: []string{}, Containers: netUse[n.Name], Builtin: dockerinfo.BuiltinNetwork(n.Name)}
		nw.ProxyLike = !nw.Builtin && dockerinfo.ProxyLike(n.Name)
		for _, c := range n.IPAM.Config {
			if _, _, err := net.ParseCIDR(c.Subnet); err == nil && len(nw.Subnets) < dockerinfo.MaxListItems {
				nw.Subnets = append(nw.Subnets, c.Subnet)
			}
			if net.ParseIP(c.Gateway) != nil && len(nw.Gateways) < dockerinfo.MaxListItems {
				nw.Gateways = append(nw.Gateways, c.Gateway)
			}
		}
		if pn := n.Labels[labelProject]; dockerinfo.ValidName(pn) {
			nw.Project = pn
		}
		inv.Networks = append(inv.Networks, nw)
	}
	return inv
}

func firstName(r apiContainer) string {
	if len(r.Names) == 0 {
		return ""
	}
	return strings.TrimPrefix(r.Names[0], "/")
}

func health(status string) string {
	switch {
	case strings.Contains(status, "(healthy)"):
		return "healthy"
	case strings.Contains(status, "(unhealthy)"):
		return "unhealthy"
	case strings.Contains(status, "(health: starting)"):
		return "starting"
	}
	return ""
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Tool locations (Debian/Ubuntu docker.io, docker-compose(-v2), Docker CE).
var (
	engineBins     = []string{"/usr/bin/dockerd", "/usr/sbin/dockerd"}
	cliBins        = []string{"/usr/bin/docker"}
	composePlugins = []string{"/usr/libexec/docker/cli-plugins/docker-compose", "/usr/lib/docker/cli-plugins/docker-compose", "/usr/local/lib/docker/cli-plugins/docker-compose", "/usr/local/libexec/docker/cli-plugins/docker-compose"}
	rootlessBins   = []string{"/usr/bin/dockerd-rootless.sh", "/usr/bin/rootlesskit"}
)

func (p *Probe) anyFile(paths []string) bool {
	for _, x := range paths {
		if fi, err := os.Stat(p.path(x)); err == nil && fi.Mode().IsRegular() {
			return true
		}
	}
	return false
}

var envKeys = map[string]string{"PUID": "puid", "PGID": "pgid", "TZ": "tz", "UMASK": "umask", "UMASK_SET": "umask"}
var digitsRE = regexp.MustCompile(`^[0-9]{1,10}$`)
var umaskRE = regexp.MustCompile(`^0?[0-7]{3}$`)

func (p *Probe) detect(ctx context.Context, cfg dockerinfo.Config) dockerinfo.Detect {
	d := dockerinfo.Detect{
		Tools:                dockerinfo.ToolPresence{Engine: p.anyFile(engineBins), CLI: p.anyFile(cliBins), ComposePlugin: p.anyFile(composePlugins), RootlessExtra: p.anyFile(rootlessBins)},
		Endpoints:            []dockerinfo.EndpointStatus{},
		UnconfiguredRootless: []int{},
		Projects:             []dockerinfo.Project{},
		InstallPackages:      []string{},
		Suggestions:          dockerinfo.Suggestions{ProxyNetworks: []string{}},
	}
	d.Distro = p.distro()
	if !d.Tools.Engine || !d.Tools.ComposePlugin {
		d.InstallPackages = installPackages(d.Distro, d.Tools)
	}
	d.HostTimezone = p.hostTimezone()
	configured := map[int]bool{}
	for _, e := range cfg.Endpoints {
		if e.Mode == dockerinfo.ModeRootless {
			configured[e.UID] = true
		}
	}
	d.UnconfiguredRootless = p.rootlessSockets(configured)

	configParents, workParents := map[string]int{}, map[string]int{}
	env := map[string]map[string]int{"puid": {}, "pgid": {}, "tz": {}, "umask": {}}
	proxySeen := map[string]bool{}
	inspected := 0
	for _, e := range cfg.Endpoints {
		st, c := p.status(ctx, e)
		d.Endpoints = append(d.Endpoints, st)
		if c == nil {
			continue
		}
		rows, err := c.containerList(ctx)
		var nets []apiNetwork
		_ = c.get(ctx, "/networks", &nets)
		if err == nil {
			inv := Build(st, cfg, p.facts(), rows, nil, nil, nets)
			p.markAdoptions(e.ID, inv.Projects)
			for _, pr := range inv.Projects {
				if len(d.Projects) < dockerinfo.MaxProjects {
					pr.Endpoint = e.ID
					d.Projects = append(d.Projects, pr)
				}
				if pr.WorkingDir != "" && pr.WorkingDir != "/" {
					workParents[filepath.Dir(pr.WorkingDir)]++
				}
			}
			for _, ct := range inv.Containers {
				for _, m := range ct.Mounts {
					if m.Type == "bind" && (m.Destination == "/config" || m.Destination == "/app/config") && filepath.IsAbs(m.Source) {
						configParents[filepath.Dir(m.Source)]++
					}
				}
			}
			for _, n := range inv.Networks {
				if n.ProxyLike && !proxySeen[n.Name] {
					proxySeen[n.Name] = true
					d.Suggestions.ProxyNetworks = append(d.Suggestions.ProxyNetworks, n.Name)
				}
			}
			for _, r := range rows {
				if inspected >= maxInspect || !hex64.MatchString(r.ID) {
					continue
				}
				inspected++
				var in struct{ Config struct{ Env []string } }
				if c.get(ctx, "/containers/"+r.ID+"/json", &in) != nil {
					continue
				}
				for _, kv := range in.Config.Env {
					k, v, ok := strings.Cut(kv, "=")
					key, want := envKeys[k]
					if !ok || !want {
						continue
					}
					switch {
					case (key == "puid" || key == "pgid") && digitsRE.MatchString(v):
					case key == "tz" && dockerinfo.ValidTimezone(v):
					case key == "umask" && umaskRE.MatchString(v):
					default:
						continue
					}
					env[key][v]++
				}
			}
		}
		c.close()
	}
	d.ContainersScanned = inspected
	sort.Strings(d.Suggestions.ProxyNetworks)
	d.Suggestions.AppdataRoot = topPath(configParents)
	d.Suggestions.StacksRoot = topPath(workParents)
	d.Suggestions.PUID = topValue(env["puid"])
	d.Suggestions.PGID = topValue(env["pgid"])
	d.Suggestions.TZ = topValue(env["tz"])
	d.Suggestions.UMASK = topValue(env["umask"])
	return d
}

func topPath(m map[string]int) *dockerinfo.PathSuggestion {
	for k := range m {
		if k == "/" || !filepath.IsAbs(k) || len(k) > dockerinfo.MaxString {
			delete(m, k)
		}
	}
	v, n, _, ok := dockerinfo.TopValue(m)
	if !ok {
		return nil
	}
	return &dockerinfo.PathSuggestion{Path: v, Count: n, Confidence: "likely"}
}

func topValue(m map[string]int) *dockerinfo.ValueSuggestion {
	v, n, total, ok := dockerinfo.TopValue(m)
	if !ok {
		return nil
	}
	return &dockerinfo.ValueSuggestion{Value: v, Count: n, Total: total}
}

func (p *Probe) readSmall(abs string) string {
	f, err := os.OpenFile(p.path(abs), os.O_RDONLY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return ""
	}
	defer f.Close()
	b, _ := io.ReadAll(io.LimitReader(f, 8<<10))
	return string(b)
}

func (p *Probe) distro() string {
	for _, line := range strings.Split(p.readSmall("/etc/os-release"), "\n") {
		if v, ok := strings.CutPrefix(line, "ID="); ok {
			v = strings.Trim(v, `"'`)
			if dockerinfo.ValidID(v) {
				return v
			}
		}
	}
	return ""
}

// installPackages names the distro packages that provide what is missing.
// Onboarding shows them; it does not install anything.
func installPackages(distro string, t dockerinfo.ToolPresence) []string {
	var engine, compose string
	switch distro {
	case "ubuntu":
		engine, compose = "docker.io", "docker-compose-v2"
	case "debian":
		engine, compose = "docker.io", "docker-compose"
	default:
		return []string{}
	}
	out := []string{}
	if !t.Engine || !t.CLI {
		out = append(out, engine)
	}
	if !t.ComposePlugin {
		out = append(out, compose)
	}
	return out
}

func (p *Probe) hostTimezone() string {
	if tz := strings.TrimSpace(p.readSmall("/etc/timezone")); dockerinfo.ValidTimezone(tz) {
		return tz
	}
	if target, err := os.Readlink(p.path("/etc/localtime")); err == nil {
		if _, tz, ok := strings.Cut(target, "zoneinfo/"); ok && dockerinfo.ValidTimezone(tz) {
			return tz
		}
	}
	return ""
}

// rootlessSockets lists uids with a rootless Docker socket that the
// configuration does not name (a hint to add them).
func (p *Probe) rootlessSockets(configured map[int]bool) []int {
	out := []int{}
	ents, err := os.ReadDir(p.path("/run/user"))
	if err != nil {
		return out
	}
	for i, e := range ents {
		if i >= 256 {
			break
		}
		uid, err := strconv.Atoi(e.Name())
		if err != nil || uid < 1 || configured[uid] {
			continue
		}
		fi, err := os.Lstat(p.path(filepath.Join("/run/user", e.Name(), "docker.sock")))
		if err == nil && fi.Mode()&os.ModeSocket != 0 {
			out = append(out, uid)
		}
	}
	sort.Ints(out)
	return out
}
