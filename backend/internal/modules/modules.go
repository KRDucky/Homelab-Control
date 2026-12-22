// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

// Package modules is the minimal, compiled-in module registry (M2-3; D-10
// approved architecture, docs/m2/M2-3-DESIGN-REVIEW.md §5). A module
// declares the API route prefix and broker op prefix it owns; an
// administrator can disable it in a root-owned file read at start by both
// hc-api and hc-broker. Disabled modules have no routes (404, identical to an
// unknown route) and their broker operations are refused.
//
// There is no runtime loading, no third-party module and no way to change the
// setting through the API: this package holds no privileged code and executes
// nothing, so hc-api may import it.
package modules

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"syscall"
)

// DefaultPath is the administrator's module setting.
const DefaultPath = "/etc/homelab-control/modules.json"

// Module is one compiled-in, first-party module.
type Module struct {
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Scopes      []string `json:"scopes"`
	// APIPrefix: every route under it belongs to the module.
	APIPrefix string `json:"-"`
	// OpPrefix: every broker op whose name starts with it belongs to the module.
	OpPrefix string `json:"-"`
	// Path is the module's page in the web UI.
	Path string `json:"path"`
}

var registry = []Module{
	{
		ID:          "services",
		Title:       "Services",
		Description: "systemd units: inventory, timers and sockets, unit details and logs; start/stop/restart, boot-time enable/disable, and closed systemctl verbs (mask, drop-in, daemon-reload, host power) through reviewed operations",
		Scopes:      []string{"services.read", "services.logs", "services.files", "services.operate", "services.configure", "services.systemctl"},
		APIPrefix:   "/api/v1/services",
		OpPrefix:    "services.",
		Path:        "/services",
	},
	{
		ID:          "storage",
		Title:       "Storage",
		Description: "disk inventory, a non-executing partition dry run, a GPT partition plan/apply, persistent ext4 mounts under /mnt and /srv, on-demand probing and manual drive-bay layouts",
		Scopes:      []string{"storage.read", "storage.probe", "layout.manage", "storage.partition", "storage.mount", "storage.lvm"},
		APIPrefix:   "/api/v1/storage",
		OpPrefix:    "storage.",
		Path:        "/storage",
	},
	{
		ID:          "packages",
		Title:       "Software",
		Description: "Software Center: package search, installed list, pending-update preview and configured sources from the local cache; APT settings and archive mirror changes with packages.configure",
		Scopes:      []string{"packages.read", "packages.configure"},
		APIPrefix:   "/api/v1/packages",
		OpPrefix:    "packages.",
		Path:        "/software",
	},
	{ID: "networking", Title: "Networking", Description: "Reverse Proxy: read-only Traefik inventory, diagnostics and label previews", Scopes: []string{"networking.proxy.read"}, APIPrefix: "/api/v1/networking", Path: "/networking/reverse-proxy/traefik"},
	{ID: "mergerfs", Title: "MergerFS", Description: "MergerFS pools and optional SnapRAID: read-only inventory, plus plan/apply mount, definition, sync, scrub, and filtered recovery", Scopes: []string{"mergerfs.read", "mergerfs.configure", "mergerfs.maintain"}, APIPrefix: "/api/v1/mergerfs", OpPrefix: "mergerfs.", Path: "/storage/mergerfs"},
	{ID: "zfs", Title: "ZFS", Description: "read-only OpenZFS inventory from the local host", Scopes: []string{"zfs.read"}, APIPrefix: "/api/v1/zfs", OpPrefix: "zfs.", Path: "/storage/zfs"},
	{ID: "lvm", Title: "LVM", Description: "read-only LVM inventory from the local host", Scopes: []string{"lvm.read"}, APIPrefix: "/api/v1/lvm", OpPrefix: "lvm.", Path: "/storage/lvm"},
	{ID: "btrfs", Title: "Btrfs", Description: "read-only Btrfs inventory from the local host", Scopes: []string{"btrfs.read"}, APIPrefix: "/api/v1/btrfs", OpPrefix: "btrfs.", Path: "/storage/btrfs"},
	{ID: "ext4", Title: "ext4", Description: "ext4 inventory from the local host, plus a destructive ext4 format plan/apply", Scopes: []string{"ext4.read", "ext4.format"}, APIPrefix: "/api/v1/ext4", OpPrefix: "ext4.", Path: "/storage/ext4"},
	{ID: "mdadm", Title: "Software RAID (mdadm)", Description: "read-only Linux software RAID inventory from /proc/mdstat on the local host", Scopes: []string{"mdadm.read"}, APIPrefix: "/api/v1/mdadm", OpPrefix: "mdadm.", Path: "/storage/mdadm"},
	{ID: "f2fs", Title: "f2fs", Description: "read-only f2fs inventory from the local host", Scopes: []string{"f2fs.read"}, APIPrefix: "/api/v1/f2fs", Path: "/storage/f2fs"},
	{ID: "xfs", Title: "XFS", Description: "read-only XFS inventory from the local host", Scopes: []string{"xfs.read"}, APIPrefix: "/api/v1/xfs", OpPrefix: "xfs.", Path: "/storage/xfs"},
	// M11 read-only networking. Op prefixes tie each broker op to its module
	// so disabling the module also refuses the op.
	{ID: "ports", Title: "Port use", Description: "read-only host-wide map of listening ports and the process, unit or container that owns them", Scopes: []string{"networking.ports.read"}, APIPrefix: "/api/v1/ports", OpPrefix: "network.ports.", Path: "/network/ports"},
	{ID: "bonds", Title: "Bonds / LACP", Description: "read-only kernel bonding and LACP (802.3ad) inventory with the observed configuration stack", Scopes: []string{"networking.bonds.read"}, APIPrefix: "/api/v1/bonds", Path: "/network/bonds"},
	{ID: "firewall", Title: "Firewall", Description: "read-only view of the active firewall backend and its saved configuration", Scopes: []string{"networking.firewall.read"}, APIPrefix: "/api/v1/firewall", OpPrefix: "network.firewall.", Path: "/network/firewall"},
	// M12-1: read-only Docker views through the opt-in hc-docker-probe helper.
	// M12-2: onboarding (presets and directories) and the directory picker.
	{ID: "docker", Title: "Docker", Description: "Docker endpoints, Compose projects with ownership, containers, images, volumes and networks, plus onboarding (detect, presets and directories) and the directory picker", Scopes: []string{"docker.read", "docker.configure"}, APIPrefix: "/api/v1/docker", OpPrefix: "docker.", Path: "/docker"},
}

// All returns the registered modules.
func All() []Module { return slices.Clone(registry) }

// Get returns a module by ID.
func Get(id string) (Module, bool) {
	for _, m := range registry {
		if m.ID == id {
			return m, true
		}
	}
	return Module{}, false
}

// ForRoute returns the module owning an API path ("" for core routes). A
// route belongs to a module when the path equals its prefix or continues it
// with '/'.
func ForRoute(path string) string {
	for _, m := range registry {
		if path == m.APIPrefix || strings.HasPrefix(path, m.APIPrefix+"/") {
			return m.ID
		}
	}
	return ""
}

// ForOp returns the module owning a broker op ("" for core ops).
func ForOp(op string) string {
	for _, m := range registry {
		if m.OpPrefix != "" && strings.HasPrefix(op, m.OpPrefix) {
			return m.ID
		}
	}
	return ""
}

// Set is the effective enablement. The zero value enables every module.
type Set struct {
	disabled map[string]bool
	// Reason explains a fail-closed state ("" when the setting was read).
	Reason string
}

// Enabled reports whether module id is enabled; core ("") always is.
func (s Set) Enabled(id string) bool { return id == "" || !s.disabled[id] }

// Disabled lists disabled module IDs.
func (s Set) Disabled() []string {
	var out []string
	for _, m := range registry {
		if s.disabled[m.ID] {
			out = append(out, m.ID)
		}
	}
	return out
}

// AllDisabled is the fail-closed state: every module disabled.
func AllDisabled(reason string) Set {
	s := Set{disabled: map[string]bool{}, Reason: reason}
	for _, m := range registry {
		s.disabled[m.ID] = true
	}
	return s
}

type file struct {
	Version  int      `json:"version"`
	Disabled []string `json:"disabled"`
}

const maxFile = 16 << 10

// ErrUnsafe marks a setting file with unsafe ownership or permissions.
var ErrUnsafe = errors.New("module setting file is not root-owned or is group/world-writable")

// Load reads the setting. A missing file means every module is enabled. Any
// other problem is an error; callers then use AllDisabled (fail closed).
// requireRoot checks that the file is owned by uid 0 (production); tests pass
// false.
func Load(path string, requireRoot bool) (Set, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return Set{disabled: map[string]bool{}}, nil
	}
	if err != nil {
		return Set{}, fmt.Errorf("%s: %w", path, err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return Set{}, err
	}
	if !fi.Mode().IsRegular() {
		return Set{}, fmt.Errorf("%s: not a regular file", path)
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return Set{}, fmt.Errorf("%s: %w", path, ErrUnsafe)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && requireRoot && st.Uid != 0 {
		return Set{}, fmt.Errorf("%s: %w", path, ErrUnsafe)
	}
	b, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	if err != nil {
		return Set{}, err
	}
	if len(b) > maxFile {
		return Set{}, fmt.Errorf("%s: larger than %d bytes", path, maxFile)
	}
	return Parse(b)
}

// Parse strictly decodes the setting: {"version":1,"disabled":["id",...]}.
// Unknown fields, unknown module IDs and trailing data are errors.
func Parse(b []byte) (Set, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var f file
	if err := dec.Decode(&f); err != nil {
		return Set{}, fmt.Errorf("module setting: %w", err)
	}
	if dec.More() {
		return Set{}, errors.New("module setting: trailing data")
	}
	if f.Version != 1 {
		return Set{}, fmt.Errorf("module setting: unsupported version %d", f.Version)
	}
	s := Set{disabled: map[string]bool{}}
	for _, id := range f.Disabled {
		if _, ok := Get(id); !ok {
			return Set{}, fmt.Errorf("module setting: unknown module %q", id)
		}
		s.disabled[id] = true
	}
	return s, nil
}

// LoadOrFailClosed is Load that never returns an error: an unreadable or
// invalid setting disables every module and records why.
func LoadOrFailClosed(path string, requireRoot bool) Set {
	s, err := Load(path, requireRoot)
	if err != nil {
		return AllDisabled("The module setting " + path + " could not be used (" + err.Error() + "), so every optional module is disabled.")
	}
	return s
}
