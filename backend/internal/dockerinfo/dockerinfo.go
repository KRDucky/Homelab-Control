// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

// Package dockerinfo holds the M12-1 read-only Docker model shared by the
// hc-docker-probe helper, the broker and hc-api: the helper protocol, the
// root-owned endpoint configuration, project owner classification and the
// bounds every layer re-checks. It opens no socket and runs no program.
package dockerinfo

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// ProbeVersion is the hc-docker-probe protocol version.
const ProbeVersion = 1

// Helper operations. Each is read-only.
const (
	OpEndpoints = "endpoints"
	OpInventory = "inventory"
	OpDetect    = "detect"
)

// Endpoint modes.
const (
	ModeRootful  = "rootful"
	ModeRootless = "rootless"
)

// Project owners (M12 design, "Ownership and other managers").
const (
	OwnerHomeControl = "homecontrol"
	OwnerArcane      = "arcane"
	OwnerDockhand    = "dockhand"
	OwnerKomodo      = "komodo"
	OwnerGit         = "git"
	OwnerUnknown     = "unknown"
)

// Bounds. The helper stops collecting at these and sets Truncated; hc-api
// rejects a response that exceeds them.
const (
	MaxEndpoints  = 16
	MaxContainers = 500
	MaxImages     = 1000
	MaxVolumes    = 1000
	MaxNetworks   = 256
	MaxProjects   = 500
	MaxPorts      = 64
	MaxMounts     = 64
	MaxListItems  = 64
	MaxString     = 512
	MaxManagers   = 16
)

// DefaultRootfulSocket is the system daemon socket used when no configuration
// file exists (owner 2026-12-18: rootful by default).
const DefaultRootfulSocket = "/var/run/docker.sock"

// ConfigPath is the root-owned endpoint configuration.
const ConfigPath = "/etc/homelab-control/docker.json"

// HomeControlMarker is the file HomeControl writes in each project it owns.
const HomeControlMarker = "homecontrol.json"

var (
	idRE    = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)
	nameRE  = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
	hexIDRE = regexp.MustCompile(`^[a-f0-9]{12,64}$`)
	tzRE    = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_+-]{0,40}(/[A-Za-z0-9_+-]{1,40}){0,2}$`)
)

// ValidID reports whether s is a valid endpoint identifier.
func ValidID(s string) bool { return idRE.MatchString(s) }

// ValidName reports whether s is a valid Docker object or Compose name.
func ValidName(s string) bool { return nameRE.MatchString(s) }

// ValidTimezone reports whether s looks like an IANA zone name.
func ValidTimezone(s string) bool { return tzRE.MatchString(s) && !strings.Contains(s, "..") }

// ProbeRequest is the only thing the broker sends the helper. Endpoint is an
// identifier from the configuration, never a path.
type ProbeRequest struct {
	Version  int    `json:"version"`
	Op       string `json:"op"`
	Endpoint string `json:"endpoint,omitempty"`
}

// UnmarshalRequest strictly decodes and validates a helper request.
func UnmarshalRequest(b []byte) (ProbeRequest, error) {
	var r ProbeRequest
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return ProbeRequest{}, err
	}
	if r.Version != ProbeVersion {
		return ProbeRequest{}, fmt.Errorf("protocol version %d unsupported", r.Version)
	}
	switch r.Op {
	case OpEndpoints, OpDetect:
		if r.Endpoint != "" {
			return ProbeRequest{}, errors.New("endpoint not accepted for this op")
		}
	case OpInventory:
		if !ValidID(r.Endpoint) {
			return ProbeRequest{}, errors.New("invalid endpoint id")
		}
	default:
		return ProbeRequest{}, errors.New("unknown op")
	}
	return r, nil
}

// ProbeResult is the helper's answer. Exactly one of the payloads is set for
// a successful op; Unavailable explains a failure in operator words.
type ProbeResult struct {
	Version      int              `json:"version"`
	Unavailable  string           `json:"unavailable,omitempty"`
	NotFound     bool             `json:"notFound,omitempty"`
	ConfigSource string           `json:"configSource,omitempty"`
	Endpoints    []EndpointStatus `json:"endpoints,omitempty"`
	Inventory    *Inventory       `json:"inventory,omitempty"`
	Detect       *Detect          `json:"detect,omitempty"`
}

// Helper states every docker.* view reports, so the UI can tell "Docker is
// down" from "the helper is not enabled" from "configuration is invalid".
const (
	HelperAvailable   = "available"   // the helper answered
	HelperDisabled    = "disabled"    // the helper socket is absent (opt-in marker missing)
	HelperUnavailable = "unavailable" // the helper answered but could not do the op (Reason)
	HelperError       = "error"       // the helper's answer was unreadable or failed validation
)

// EndpointList is the docker.endpoints.list answer.
type EndpointList struct {
	Helper       string           `json:"helper"`
	Reason       string           `json:"reason,omitempty"`
	ConfigSource string           `json:"configSource,omitempty"` // "default" or "file"
	Endpoints    []EndpointStatus `json:"endpoints"`
}

// InventoryView is the docker.inventory answer.
type InventoryView struct {
	Helper    string     `json:"helper"`
	Reason    string     `json:"reason,omitempty"`
	Inventory *Inventory `json:"inventory,omitempty"`
}

// DetectView is the docker.onboarding.detect answer.
type DetectView struct {
	Helper string  `json:"helper"`
	Reason string  `json:"reason,omitempty"`
	Detect *Detect `json:"detect,omitempty"`
}

// EndpointStatus describes one configured daemon. Socket paths are never
// included: the browser sees the id, label and mode only.
type EndpointStatus struct {
	ID        string      `json:"id"`
	Label     string      `json:"label"`
	Mode      string      `json:"mode"`
	UID       *int        `json:"uid,omitempty"`
	Reachable bool        `json:"reachable"`
	Reason    string      `json:"reason,omitempty"`
	Engine    *EngineInfo `json:"engine,omitempty"`
}

// EngineInfo is the daemon's self-description (version, not configuration).
type EngineInfo struct {
	Version    string `json:"version"`
	APIVersion string `json:"apiVersion"`
	OS         string `json:"os"`
	Arch       string `json:"arch"`
	Rootless   bool   `json:"rootless"`
}

// Inventory is one endpoint's read-only view.
type Inventory struct {
	Endpoint   EndpointStatus `json:"endpoint"`
	Projects   []Project      `json:"projects"`
	Containers []Container    `json:"containers"`
	Images     []Image        `json:"images"`
	Volumes    []Volume       `json:"volumes"`
	Networks   []Network      `json:"networks"`
	Truncated  bool           `json:"truncated"`
}

// Project is a Compose project observed through container labels.
type Project struct {
	Name             string   `json:"name"`
	Endpoint         string   `json:"endpoint,omitempty"`
	Owner            string   `json:"owner"`
	Evidence         []string `json:"evidence"`
	WorkingDir       string   `json:"workingDir,omitempty"`
	ConfigFiles      []string `json:"configFiles"`
	Services         []string `json:"services"`
	Containers       int      `json:"containers"`
	Running          int      `json:"running"`
	AdoptionRequired bool     `json:"adoptionRequired"`
	// Adopted is set when hc-docker-compose holds an adoption record for the
	// project (M12-2). AdoptionChanged is set when its files no longer match
	// the recorded hashes; writes are refused until it is adopted again.
	Adopted         bool `json:"adopted"`
	AdoptionChanged bool `json:"adoptionChanged"`
}

// Container is a container without its environment, command or labels.
type Container struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Image    string   `json:"image"`
	ImageID  string   `json:"imageId"`
	State    string   `json:"state"`
	Status   string   `json:"status"`
	Health   string   `json:"health,omitempty"`
	Project  string   `json:"project,omitempty"`
	Service  string   `json:"service,omitempty"`
	Created  int64    `json:"created"`
	Ports    []Port   `json:"ports"`
	Mounts   []Mount  `json:"mounts"`
	Networks []string `json:"networks"`
}

// Port is one port record; Public is 0 when not published.
type Port struct {
	Private int    `json:"private"`
	Public  int    `json:"public,omitempty"`
	Proto   string `json:"proto"`
	IP      string `json:"ip,omitempty"`
}

// Mount is one mount: a host path for binds, a volume name for volumes.
type Mount struct {
	Type        string `json:"type"`
	Source      string `json:"source,omitempty"`
	Name        string `json:"name,omitempty"`
	Destination string `json:"destination"`
	RW          bool   `json:"rw"`
}

// Image is one local image.
type Image struct {
	ID         string   `json:"id"`
	Tags       []string `json:"tags"`
	Digests    []string `json:"digests"`
	Size       int64    `json:"size"`
	Created    int64    `json:"created"`
	Containers int      `json:"containers"`
	Dangling   bool     `json:"dangling"`
}

// Volume is one named or anonymous volume.
type Volume struct {
	Name       string `json:"name"`
	Driver     string `json:"driver"`
	Scope      string `json:"scope"`
	Project    string `json:"project,omitempty"`
	CreatedAt  string `json:"createdAt,omitempty"`
	Containers int    `json:"containers"`
	Anonymous  bool   `json:"anonymous"`
}

// Network is one network with its address plan and attachment count.
type Network struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Driver     string   `json:"driver"`
	Scope      string   `json:"scope"`
	Internal   bool     `json:"internal"`
	Subnets    []string `json:"subnets"`
	Gateways   []string `json:"gateways"`
	Project    string   `json:"project,omitempty"`
	Containers int      `json:"containers"`
	Builtin    bool     `json:"builtin"`
	ProxyLike  bool     `json:"proxyLike"`
}

// Detect is the onboarding detect step: tools, daemons, existing projects and
// suggestions. Every suggestion is a hint the operator confirms.
type Detect struct {
	Tools                ToolPresence     `json:"tools"`
	Endpoints            []EndpointStatus `json:"endpoints"`
	UnconfiguredRootless []int            `json:"unconfiguredRootlessUids"`
	Projects             []Project        `json:"projects"`
	Suggestions          Suggestions      `json:"suggestions"`
	HostTimezone         string           `json:"hostTimezone,omitempty"`
	Distro               string           `json:"distro,omitempty"`
	InstallPackages      []string         `json:"installPackages"`
	ContainersScanned    int              `json:"containersScanned"`
}

// ToolPresence reports installed Docker components (file presence only).
type ToolPresence struct {
	Engine        bool `json:"engine"`
	CLI           bool `json:"cli"`
	ComposePlugin bool `json:"composePlugin"`
	RootlessExtra bool `json:"rootlessExtras"`
}

// Suggestions are values onboarding pre-fills with confidence "likely".
type Suggestions struct {
	AppdataRoot   *PathSuggestion  `json:"appdataRoot,omitempty"`
	StacksRoot    *PathSuggestion  `json:"stacksRoot,omitempty"`
	PUID          *ValueSuggestion `json:"puid,omitempty"`
	PGID          *ValueSuggestion `json:"pgid,omitempty"`
	TZ            *ValueSuggestion `json:"tz,omitempty"`
	UMASK         *ValueSuggestion `json:"umask,omitempty"`
	ProxyNetworks []string         `json:"proxyNetworks"`
}

// PathSuggestion is a directory seen as the common parent of Count items.
type PathSuggestion struct {
	Path       string `json:"path"`
	Count      int    `json:"count"`
	Confidence string `json:"confidence"`
}

// ValueSuggestion is the most used value of an environment variable among
// Total containers that set it. Only PUID, PGID, TZ and UMASK are read.
type ValueSuggestion struct {
	Value string `json:"value"`
	Count int    `json:"count"`
	Total int    `json:"total"`
}

// Config is the administrator's /etc/homelab-control/docker.json.
type Config struct {
	Version    int              `json:"version"`
	Endpoints  []EndpointConfig `json:"endpoints"`
	StacksRoot string           `json:"stacksRoot,omitempty"`
	Managers   []ManagerConfig  `json:"managers,omitempty"`
}

// EndpointConfig is one daemon. Rootless endpoints name the owning UID; the
// socket must be owned by it.
type EndpointConfig struct {
	ID     string `json:"id"`
	Label  string `json:"label"`
	Mode   string `json:"mode"`
	Socket string `json:"socket"`
	UID    int    `json:"uid,omitempty"`
}

// ManagerConfig names the project root of another Compose manager.
type ManagerConfig struct {
	Kind string `json:"kind"`
	Root string `json:"root"`
}

// DefaultConfig is used when docker.json does not exist.
func DefaultConfig() Config {
	return Config{Version: 1, Endpoints: []EndpointConfig{{ID: "system", Label: "System Docker", Mode: ModeRootful, Socket: DefaultRootfulSocket}}}
}

func cleanAbs(p string) bool {
	return p != "" && len(p) <= MaxString && filepath.IsAbs(p) && filepath.Clean(p) == p && p != "/" && !strings.ContainsAny(p, "\x00\n")
}

// ParseConfig strictly decodes and validates docker.json.
func ParseConfig(b []byte) (Config, error) {
	var c Config
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return Config{}, fmt.Errorf("docker.json: %w", err)
	}
	if dec.More() {
		return Config{}, errors.New("docker.json: trailing data")
	}
	if c.Version != 1 {
		return Config{}, errors.New("docker.json: version must be 1")
	}
	if len(c.Endpoints) == 0 || len(c.Endpoints) > MaxEndpoints {
		return Config{}, fmt.Errorf("docker.json: 1 to %d endpoints required", MaxEndpoints)
	}
	seen := map[string]bool{}
	for _, e := range c.Endpoints {
		if !ValidID(e.ID) || seen[e.ID] {
			return Config{}, fmt.Errorf("docker.json: endpoint id %q invalid or repeated", e.ID)
		}
		seen[e.ID] = true
		if e.Label == "" || len(e.Label) > 64 || strings.ContainsAny(e.Label, "\x00\n<>") {
			return Config{}, fmt.Errorf("docker.json: endpoint %s: label required (at most 64 characters)", e.ID)
		}
		if !cleanAbs(e.Socket) {
			return Config{}, fmt.Errorf("docker.json: endpoint %s: socket must be a clean absolute path", e.ID)
		}
		switch e.Mode {
		case ModeRootful:
			if e.UID != 0 {
				return Config{}, fmt.Errorf("docker.json: endpoint %s: rootful endpoints take no uid", e.ID)
			}
		case ModeRootless:
			if e.UID < 1 || e.UID > 1<<31-2 {
				return Config{}, fmt.Errorf("docker.json: endpoint %s: rootless endpoints need the owning uid (not 0)", e.ID)
			}
		default:
			return Config{}, fmt.Errorf("docker.json: endpoint %s: mode must be rootful or rootless", e.ID)
		}
	}
	if c.StacksRoot != "" && !cleanAbs(c.StacksRoot) {
		return Config{}, errors.New("docker.json: stacksRoot must be a clean absolute path")
	}
	if len(c.Managers) > MaxManagers {
		return Config{}, errors.New("docker.json: too many managers")
	}
	for _, m := range c.Managers {
		switch m.Kind {
		case OwnerArcane, OwnerDockhand, OwnerKomodo:
		default:
			return Config{}, fmt.Errorf("docker.json: manager kind %q unknown (arcane, dockhand or komodo)", m.Kind)
		}
		if !cleanAbs(m.Root) {
			return Config{}, fmt.Errorf("docker.json: manager %s root must be a clean absolute path", m.Kind)
		}
	}
	return c, nil
}

// Endpoint returns the configured endpoint with this id.
func (c Config) Endpoint(id string) (EndpointConfig, bool) {
	for _, e := range c.Endpoints {
		if e.ID == id {
			return e, true
		}
	}
	return EndpointConfig{}, false
}

// Within reports whether path is root or below it (path components, not
// string prefixes).
func Within(path, root string) bool {
	if !cleanAbs(path) || !cleanAbs(root) {
		return false
	}
	return path == root || strings.HasPrefix(path, root+"/")
}

// Facts are the filesystem observations classification needs. The helper
// supplies them with bounded, no-follow checks.
type Facts struct {
	HasMarker func(dir string) bool // dir/homecontrol.json is a regular file
	HasGit    func(dir string) bool // dir/.git exists
}

// Classify decides a project's owner from evidence only, in the design's
// order: HomeControl marker under stacksRoot, a configured manager root, a Git
// work tree, otherwise unknown. Only homecontrol projects need no adoption.
func Classify(workingDir string, c Config, f Facts) (owner string, evidence []string) {
	if !cleanAbs(workingDir) {
		return OwnerUnknown, []string{"no usable com.docker.compose.project.working_dir label"}
	}
	if c.StacksRoot != "" && Within(workingDir, c.StacksRoot) {
		if f.HasMarker != nil && f.HasMarker(workingDir) {
			return OwnerHomeControl, []string{"working directory is under stacksRoot", HomeControlMarker + " present"}
		}
		evidence = append(evidence, "under stacksRoot but "+HomeControlMarker+" missing")
	}
	for _, m := range c.Managers {
		if Within(workingDir, m.Root) {
			return m.Kind, append(evidence, "working directory is under the configured "+m.Kind+" root")
		}
	}
	if f.HasGit != nil && f.HasGit(workingDir) {
		return OwnerGit, append(evidence, "working directory is a Git work tree (.git present)")
	}
	return OwnerUnknown, append(evidence, "no ownership evidence")
}

// ProxyLike reports whether a network name suggests a shared reverse-proxy
// network. It is a hint only.
func ProxyLike(name string) bool {
	n := strings.ToLower(name)
	for _, k := range []string{"proxy", "traefik", "caddy", "nginx", "swag"} {
		if strings.Contains(n, k) {
			return true
		}
	}
	return false
}

// BuiltinNetwork reports Docker's own networks.
func BuiltinNetwork(name string) bool { return name == "bridge" || name == "host" || name == "none" }

var containerStates = map[string]bool{"created": true, "running": true, "paused": true, "restarting": true, "removing": true, "exited": true, "dead": true}

// ValidState reports a known container state.
func ValidState(s string) bool { return containerStates[s] }

func validOwner(s string) bool {
	switch s {
	case OwnerHomeControl, OwnerArcane, OwnerDockhand, OwnerKomodo, OwnerGit, OwnerUnknown:
		return true
	}
	return false
}

func shortStr(s string) bool { return len(s) <= MaxString && !strings.ContainsRune(s, 0) }

func validEndpoint(e EndpointStatus) error {
	if !ValidID(e.ID) || (e.Mode != ModeRootful && e.Mode != ModeRootless) || !shortStr(e.Label) || !shortStr(e.Reason) {
		return errors.New("invalid endpoint")
	}
	if e.Engine != nil && (!shortStr(e.Engine.Version) || !shortStr(e.Engine.APIVersion) || !shortStr(e.Engine.OS) || !shortStr(e.Engine.Arch)) {
		return errors.New("invalid engine info")
	}
	return nil
}

func validProject(p Project) error {
	if !ValidName(p.Name) || !validOwner(p.Owner) || len(p.Services) > MaxListItems || len(p.ConfigFiles) > MaxListItems || len(p.Evidence) > 8 || !shortStr(p.WorkingDir) {
		return fmt.Errorf("invalid project %q", p.Name)
	}
	if p.Endpoint != "" && !ValidID(p.Endpoint) {
		return fmt.Errorf("invalid project %q endpoint", p.Name)
	}
	// Only HomeControl's own projects and adopted projects whose files still
	// match the record need no adoption.
	if p.AdoptionRequired != (p.Owner != OwnerHomeControl && (!p.Adopted || p.AdoptionChanged)) {
		return fmt.Errorf("project %q: adoption flag disagrees with owner", p.Name)
	}
	if p.Owner == OwnerHomeControl && p.Adopted {
		return fmt.Errorf("project %q: HomeControl's own projects are not adopted", p.Name)
	}
	return nil
}

// ValidateEndpoints re-checks an endpoint list (hc-api, CORE side).
func ValidateEndpoints(l EndpointList) error {
	if (l.ConfigSource != "default" && l.ConfigSource != "file") || len(l.Endpoints) == 0 || len(l.Endpoints) > MaxEndpoints {
		return errors.New("invalid endpoint list")
	}
	seen := map[string]bool{}
	for _, e := range l.Endpoints {
		if err := validEndpoint(e); err != nil || seen[e.ID] {
			return errors.New("invalid endpoint list")
		}
		seen[e.ID] = true
	}
	return nil
}

// ValidateInventory re-checks an inventory (hc-api, CORE side): bounds,
// identifiers, states and owners. Unknown values fail closed.
func ValidateInventory(inv Inventory) error {
	if err := validEndpoint(inv.Endpoint); err != nil {
		return err
	}
	if len(inv.Projects) > MaxProjects || len(inv.Containers) > MaxContainers || len(inv.Images) > MaxImages || len(inv.Volumes) > MaxVolumes || len(inv.Networks) > MaxNetworks {
		return errors.New("inventory exceeds bounds")
	}
	for _, p := range inv.Projects {
		if err := validProject(p); err != nil {
			return err
		}
	}
	for _, c := range inv.Containers {
		if !hexIDRE.MatchString(c.ID) || !ValidName(c.Name) || !ValidState(c.State) || !shortStr(c.Image) || !shortStr(c.Status) || len(c.Ports) > MaxPorts || len(c.Mounts) > MaxMounts || len(c.Networks) > MaxListItems {
			return fmt.Errorf("invalid container %q", c.Name)
		}
		if c.Project != "" && !ValidName(c.Project) {
			return fmt.Errorf("invalid container %q project", c.Name)
		}
		for _, p := range c.Ports {
			if p.Private < 1 || p.Private > 65535 || p.Public < 0 || p.Public > 65535 || (p.Proto != "tcp" && p.Proto != "udp" && p.Proto != "sctp") {
				return fmt.Errorf("invalid port on %q", c.Name)
			}
		}
	}
	for _, im := range inv.Images {
		if !strings.HasPrefix(im.ID, "sha256:") || len(im.Tags) > MaxListItems || len(im.Digests) > MaxListItems {
			return errors.New("invalid image")
		}
	}
	for _, v := range inv.Volumes {
		if !shortStr(v.Name) || v.Name == "" || !shortStr(v.Driver) {
			return errors.New("invalid volume")
		}
	}
	for _, n := range inv.Networks {
		if !ValidName(n.Name) || !hexIDRE.MatchString(n.ID) || len(n.Subnets) > MaxListItems || len(n.Gateways) > MaxListItems {
			return fmt.Errorf("invalid network %q", n.Name)
		}
	}
	return nil
}

// ValidateDetect re-checks the onboarding detect result (hc-api, CORE side).
func ValidateDetect(d Detect) error {
	if len(d.Endpoints) > MaxEndpoints || len(d.Projects) > MaxProjects || len(d.UnconfiguredRootless) > 256 || len(d.InstallPackages) > 8 || len(d.Suggestions.ProxyNetworks) > MaxNetworks {
		return errors.New("detect exceeds bounds")
	}
	for _, e := range d.Endpoints {
		if err := validEndpoint(e); err != nil {
			return err
		}
	}
	for _, p := range d.Projects {
		if err := validProject(p); err != nil {
			return err
		}
	}
	if d.HostTimezone != "" && !ValidTimezone(d.HostTimezone) {
		return errors.New("invalid host timezone")
	}
	return nil
}

// TopValue returns the most frequent key of counts (ties: smallest key) and
// the total. ok is false when counts is empty.
func TopValue(counts map[string]int) (value string, count, total int, ok bool) {
	keys := make([]string, 0, len(counts))
	for k, n := range counts {
		keys = append(keys, k)
		total += n
	}
	if len(keys) == 0 {
		return "", 0, 0, false
	}
	sort.Strings(keys)
	for _, k := range keys {
		if counts[k] > count {
			value, count = k, counts[k]
		}
	}
	return value, count, total, true
}
