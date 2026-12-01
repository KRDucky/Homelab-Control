// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package replaceplan

import (
	"strings"

	"homelab-control/backend/internal/storageinfo"
)

// Membership is one pool, array or filesystem a disk (or one of its
// partitions) serves, named exactly as Plan takes it.
type Membership struct {
	Technology string `json:"technology"`
	Target     string `json:"target"`
	Member     string `json:"member"`
	// State is the member's state as the tool words it (zpool status,
	// mdadm --detail); Btrfs reports none.
	State string `json:"state,omitempty"`
}

// Locate lists where the whole disk named disk, or one of its partitions,
// is a member, from the tools' own reports. The guided swap starts from the
// failing drive, so the user never types a pool or member name.
func Locate(disk string, f Facts) []Membership {
	names := diskNames(f.Graph, disk)
	if len(names) == 0 {
		return nil
	}
	var out []Membership
	if f.ZFS != nil {
		for _, p := range f.ZFS.Pools {
			for _, v := range p.Vdevs {
				if !v.Group && v.Depth > 0 && names[devName(v.Name)] {
					out = append(out, Membership{Technology: TechZFS, Target: p.Name, Member: v.Name, State: v.State})
				}
			}
		}
	}
	if f.MD != nil {
		for _, a := range f.MD.Arrays {
			for _, m := range a.Members {
				if m.Device != "" && names[devName(m.Device)] {
					out = append(out, Membership{Technology: TechMD, Target: a.Device, Member: m.Device, State: m.State})
				}
			}
		}
	}
	if f.Btrfs != nil {
		for _, fs := range f.Btrfs.Filesystems {
			for _, d := range fs.Devices {
				if names[devName(d.Path)] {
					out = append(out, Membership{Technology: TechBtrfs, Target: fs.UUID, Member: d.Path})
				}
			}
		}
	}
	return out
}

// diskNames is the kernel and by-id names of a whole disk and its partitions.
func diskNames(g storageinfo.Graph, disk string) map[string]bool {
	var root *storageinfo.Node
	for i := range g.Nodes {
		if g.Nodes[i].Name == disk && g.Nodes[i].Kind == storageinfo.KindBlock {
			root = &g.Nodes[i]
		}
	}
	if root == nil {
		return nil
	}
	ids := map[string]bool{root.ID: true}
	for _, e := range g.Edges {
		if e.From == root.ID && e.Kind == "contains" {
			ids[e.To] = true
		}
	}
	names := map[string]bool{}
	for _, n := range g.Nodes {
		if !ids[n.ID] {
			continue
		}
		names[n.Name] = true
		for _, id := range n.Identifiers {
			if id.Kind == "by-id" {
				names[id.Value] = true
			}
		}
	}
	return names
}

// devName strips the /dev/disk/by-id/ or /dev/ prefix a tool may print.
func devName(s string) string {
	s = strings.TrimPrefix(s, byIDDir)
	return strings.TrimPrefix(s, "/dev/")
}
