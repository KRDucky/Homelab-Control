// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

// Package replaceplan is the M9 guided drive replacement planner. It checks a
// proposed replacement against what the storage tools report (zpool status,
// mdadm --detail, btrfs filesystem usage and device stats) and the storage
// graph, and lists the exact standard-tool commands the procedure uses. It
// never runs anything: every report has Executes false and every step
// Executable false.
package replaceplan

import (
	"fmt"
	"slices"
	"strings"

	"homelab-control/backend/internal/storagecap"
	"homelab-control/backend/internal/storageinfo"
	"homelab-control/backend/internal/storagetools"
)

// Technologies the planner knows.
const (
	TechZFS   = "zfs"
	TechMD    = "md"
	TechBtrfs = "btrfs"
)

// Request names what to replace. Target is the pool name (zfs), the array
// device such as /dev/md127 (md) or the filesystem UUID (btrfs). Member is the
// member as that tool reports it. New is the replacement disk's
// /dev/disk/by-id name (without the directory), never a /dev/sdX name, or its
// persistent identity as the inventory shows it ("serial:..." or "wwn:..."),
// which the plan turns into its by-id name.
type Request struct {
	Technology string `json:"technology"`
	Target     string `json:"target"`
	Member     string `json:"member"`
	New        string `json:"new"`
}

// Facts is what the API collected: the tool report of the technology and the
// storage graph. Exactly one report is set.
type Facts struct {
	ZFS   *storagetools.ZFSReport
	MD    *storagetools.MdReport
	Btrfs *storagetools.BtrfsReport
	Graph storageinfo.Graph
}

// Check is one preflight result. Status is pass, warn or fail; any fail makes
// the plan not OK.
type Check struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Detail string `json:"detail"`
}

// Step is one step of the procedure. Kind is physical (done by a person),
// command (a standard-tool command, shown as argv) or verify (a read-only
// check of the outcome).
type Step struct {
	Kind        string   `json:"kind"`
	Text        string   `json:"text"`
	Command     []string `json:"command,omitempty"`
	Destructive bool     `json:"destructive"`
	Executable  bool     `json:"executable"`
}

// Disk is the identity shown to a person, so the label on the drive can be
// checked before anything is pulled or written.
type Disk struct {
	Node   string `json:"node"`
	ByID   string `json:"by_id,omitempty"`
	Serial string `json:"serial,omitempty"`
	// ControllerSerial is the NVMe controller serial printed on the label,
	// set only when the disk reports no serial of its own.
	ControllerSerial string `json:"controller_serial,omitempty"`
	// ConfirmWith is the label serial a replacement is confirmed with: the
	// disk's own serial, else its NVMe controller serial when no other disk
	// in the observation shares that controller (U.2/U.3 and single-namespace
	// M.2 drives). Empty when the label cannot tell the disk apart.
	ConfirmWith string `json:"confirm_with,omitempty"`
	Persistent  string `json:"persistent_id,omitempty"`
	SizeBytes   uint64 `json:"size_bytes,omitempty"`
}

// Report is the plan.
type Report struct {
	OK       bool     `json:"ok"`
	Checks   []Check  `json:"checks"`
	Steps    []Step   `json:"steps"`
	Old      *Disk    `json:"old,omitempty"`
	New      *Disk    `json:"new,omitempty"`
	Executes bool     `json:"executes"`
	Notes    []string `json:"notes"`
}

type planner struct {
	rep   Report
	graph storageinfo.Graph
}

func (p *planner) check(id, status, format string, a ...any) {
	p.rep.Checks = append(p.rep.Checks, Check{ID: id, Status: status, Detail: fmt.Sprintf(format, a...)})
}

func (p *planner) step(kind, text string, destructive bool, argv ...string) {
	p.rep.Steps = append(p.rep.Steps, Step{Kind: kind, Text: text, Command: argv, Destructive: destructive})
}

// Plan checks req against facts. It does not partition, format, replace,
// fail, remove or add anything.
func Plan(req Request, f Facts) Report {
	p := &planner{rep: Report{Checks: []Check{}, Steps: []Step{}, Notes: []string{}}, graph: f.Graph}
	var ok bool
	if req.New, ok = p.resolveNew(req.New); !ok {
		p.rep.OK = false
		return p.rep
	}
	newDisk := p.candidate(req.New)
	switch req.Technology {
	case TechZFS:
		p.zfs(req, f.ZFS, newDisk)
	case TechMD:
		p.md(req, f.MD, newDisk)
	case TechBtrfs:
		p.btrfs(req, f.Btrfs, newDisk)
	default:
		p.check("technology", "fail", "technology must be zfs, md or btrfs")
	}
	p.rep.Notes = append(p.rep.Notes,
		"This is a plan. Nothing was run. Each command is the distribution's own tool; run it only after the checks pass and the drive labels match.",
		"Keep the old disk until the rebuild has finished and a scrub or check is clean.")
	for i := range p.rep.Steps {
		p.rep.Steps[i].Executable = false
	}
	p.rep.OK = !slices.ContainsFunc(p.rep.Checks, func(c Check) bool { return c.Status == "fail" })
	p.rep.Executes = false
	return p.rep
}

// node finds a graph node by kernel name or by-id name.
func (p *planner) node(name string) *storageinfo.Node {
	name = strings.TrimPrefix(name, "/dev/disk/by-id/")
	name = strings.TrimPrefix(name, "/dev/")
	for i := range p.graph.Nodes {
		n := &p.graph.Nodes[i]
		if n.Name == name {
			return n
		}
		for _, id := range n.Identifiers {
			if id.Kind == "by-id" && id.Value == name {
				return n
			}
		}
	}
	return nil
}

func (p *planner) disk(n *storageinfo.Node) *Disk {
	d := &Disk{Node: n.Name, Persistent: n.PersistentID, SizeBytes: n.SizeBytes}
	for _, id := range n.Identifiers {
		if id.Kind == "by-id" && d.ByID == "" {
			d.ByID = id.Value
		}
	}
	// Serial is the device's own. An NVMe controller serial is shared by
	// every namespace of the controller, so it confirms a replacement only
	// when this observation shows one disk with it.
	// Either kind confirms only when no other whole disk reports the same
	// value as a serial or a controller serial, ambiguous or not.
	serial, controller := storageinfo.LabelSerial(*n)
	if controller {
		d.ControllerSerial = serial
	} else {
		d.Serial = serial
	}
	if serial != "" && p.serialCount(serial) == 1 {
		d.ConfirmWith = serial
	}
	return d
}

// serialCount counts the whole disks that report s as a serial or a
// controller serial, including values the inventory marked ambiguous.
func (p *planner) serialCount(s string) int {
	count := 0
	for _, n := range p.graph.Nodes {
		if n.Kind != storageinfo.KindBlock {
			continue
		}
		for _, id := range n.Identifiers {
			if (id.Kind == storageinfo.KindSerial || id.Kind == storageinfo.KindControllerSerial) && id.Value == s {
				count++
				break
			}
		}
	}
	return count
}

// labelOf names a disk for a person: by the serial printed on its label
// (owner decision 2026-12-21), else by its persistent identity.
func labelOf(d *Disk) string {
	if d.Serial != "" {
		return "the disk with serial " + d.Serial
	}
	if d.ControllerSerial != "" {
		return "the disk with controller serial " + d.ControllerSerial
	}
	if d.Persistent != "" {
		return "the disk " + d.Persistent + " (no serial reported)"
	}
	return "a disk without a persistent identity"
}

// explicitWWN returns the canonical designator of a "wwn:naa.X" or
// "wwn:eui.X" identity, and false for any other identity or a bare-hex WWN,
// whose designator type the spelling does not say.
func explicitWWN(id string) (string, bool) {
	tier, value, ok := strings.Cut(id, ":")
	if !ok || storagecap.IdentityKind(tier) != storagecap.IdentityWWN {
		return "", false
	}
	v := strings.ToLower(strings.TrimSpace(value))
	if !strings.HasPrefix(v, "naa.") && !strings.HasPrefix(v, "eui.") {
		return "", false
	}
	return storagecap.CanonicalIdentity(storagecap.IdentityWWN, v, false)
}

// persistKey parses "tier:value" for an assignable tier (wwn, nvme-uuid,
// serial) and returns its storagecap comparison key, so every accepted
// spelling of one disk compares equal. A WWN compares by its digits, so
// "wwn:eui.X" and "wwn:naa.X" name the same disk; no disk reports both.
func persistKey(id string) (string, bool) {
	tier, value, ok := strings.Cut(id, ":")
	k := storagecap.IdentityKind(tier)
	if !ok || value == "" || !k.Strongest() {
		return "", false
	}
	return storagecap.IdentityKey(k, value), true
}

// candidate checks the replacement disk: a whole disk with a persistent
// identity, no partitions, no signature, not mounted and not in use.
func (p *planner) candidate(byID string) *storageinfo.Node {
	if byID == "" || strings.ContainsAny(byID, "/ \x00") || strings.HasPrefix(byID, "sd") || strings.HasPrefix(byID, "nvme") && !strings.Contains(byID, "-") {
		p.check("new-identity", "fail", "the new disk must be named by its /dev/disk/by-id name, not a kernel name like sdb")
		return nil
	}
	n := p.node(byID)
	if n == nil {
		p.check("new-present", "fail", "no disk named %s is present", byID)
		return nil
	}
	p.rep.New = p.disk(n)
	p.rep.New.ByID = byID
	if n.Kind != storageinfo.KindBlock {
		p.check("new-whole-disk", "fail", "%s is a %s device, not a whole disk", byID, n.Kind)
		return n
	}
	if n.PersistentID == "" {
		p.check("new-identity", "fail", "%s has no persistent identity (WWN or serial); it cannot be confirmed by its label", byID)
	} else {
		p.check("new-identity", "pass", "%s is %s", byID, labelOf(p.rep.New))
		if p.rep.New.ConfirmWith == "" {
			p.check("new-serial", "warn", "%s has no label serial that tells it apart from other disks (an NVMe controller serial shared by several namespaces, or none), so Homelab Control cannot run this replacement (it needs the label serial typed in); run the steps by hand after checking the label", byID)
		}
	}
	var used []string
	for _, e := range p.graph.Edges {
		if e.From == n.ID && (e.Kind == "contains" || e.Kind == "used-by" || e.Kind == "has-signature") {
			used = append(used, e.Kind)
		}
	}
	for _, c := range p.graph.Claims {
		if c.Node == n.ID {
			used = append(used, "claimed by "+c.Technology)
		}
	}
	switch {
	case slices.Contains(p.graph.Notes, storageinfo.NoteSignaturesNotProbed):
		// No has-signature edge proves nothing until signatures were probed: an
		// unmounted filesystem or array member has no edge or claim either.
		p.check("new-unused", "fail", "on-disk signatures were not probed, so %s cannot be certified blank; probe storage first (needs storage.probe)", byID)
	case n.Mountpoint != "":
		p.check("new-unused", "fail", "%s is mounted at %s", byID, n.Mountpoint)
	case len(used) > 0:
		p.check("new-unused", "fail", "%s is not blank (%s); clear it deliberately first, this planner never wipes a disk", byID, strings.Join(slices.Compact(used), ", "))
	default:
		p.check("new-unused", "pass", "lsblk shows no partitions, signatures, holders or mounts on %s; the disk itself is read again at review and before anything runs", byID)
	}
	return n
}

// size compares the replacement with the device it replaces.
func (p *planner) size(old, nw *storageinfo.Node) {
	if old == nil || nw == nil || old.SizeBytes == 0 || nw.SizeBytes == 0 {
		p.check("new-size", "warn", "the sizes could not both be read; the tool refuses a disk that is too small")
		return
	}
	if nw.SizeBytes < old.SizeBytes {
		p.check("new-size", "fail", "the new disk (%d bytes) is smaller than the one it replaces (%d bytes)", nw.SizeBytes, old.SizeBytes)
		return
	}
	p.check("new-size", "pass", "the new disk (%d bytes) is at least as large as the one it replaces (%d bytes)", nw.SizeBytes, old.SizeBytes)
}

// oldDisk returns the whole disk behind a member (the member itself, or the
// disk that contains a member partition).
func (p *planner) oldDisk(member string) (*storageinfo.Node, *storageinfo.Node) {
	m := p.node(member)
	if m == nil || m.Kind == storageinfo.KindBlock {
		return m, m
	}
	for _, e := range p.graph.Edges {
		if e.To == m.ID && e.Kind == "contains" {
			for i := range p.graph.Nodes {
				if p.graph.Nodes[i].ID == e.From {
					return m, &p.graph.Nodes[i]
				}
			}
		}
	}
	return m, nil
}

func (p *planner) physical(old, nw *Disk) {
	oldText := "the failing disk"
	if old != nil && (old.Serial != "" || old.ControllerSerial != "") {
		oldText = labelOf(old)
	}
	newText := "the new disk"
	if nw != nil && (nw.Serial != "" || nw.ControllerSerial != "") {
		newText = "the new " + strings.TrimPrefix(labelOf(nw), "the ")
	}
	p.step("physical", "Find "+oldText+" by its label (and its bay in Drive layout, if mapped). Check "+newText+" by its label. Do not go by /dev names.", false)
}

// resolveNew turns a persistent identity ("wwn:...", "nvme-uuid:..." or
// "serial:...", in any spelling the storage write operations accept) into the
// disk's /dev/disk/by-id name, the only form a command uses. A by-id name is
// returned unchanged. It fails the plan when the disk is absent or has no
// by-id name (hc-api learns those names from the storage probe).
func (p *planner) resolveNew(name string) (string, bool) {
	key, ok := persistKey(name)
	if !ok {
		return name, true
	}
	var match *storageinfo.Node
	for i := range p.graph.Nodes {
		n := &p.graph.Nodes[i]
		if k, _ := persistKey(n.PersistentID); k != key || n.Kind != storageinfo.KindBlock {
			continue
		}
		// A name that spells its designator (naa. or eui.) names only a
		// disk with that designator; the digits alone are not enough.
		if want, ok := explicitWWN(name); ok {
			if got, _ := explicitWWN(n.PersistentID); got != want {
				continue
			}
		}
		// The key compares a WWN by its hex digits, so naa.X and eui.X meet
		// here. Two disks that match cannot be told apart: refuse.
		if match != nil {
			p.check("new-identity", "fail", "%s matches more than one disk (%s and %s); name the new disk by its /dev/disk/by-id name", name, match.Name, n.Name)
			return "", false
		}
		match = n
	}
	if match != nil {
		n := match
		var ids []string
		for _, id := range n.Identifiers {
			if id.Kind == "by-id" && !id.Ambiguous {
				ids = append(ids, id.Value)
			}
		}
		// Prefer a name that carries the serial (ata-, nvme-, virtio-, scsi-)
		// over a bare wwn- name; both are stable.
		slices.SortFunc(ids, func(a, b string) int {
			if wa, wb := strings.HasPrefix(a, "wwn-"), strings.HasPrefix(b, "wwn-"); wa != wb {
				if wa {
					return 1
				}
				return -1
			}
			return strings.Compare(a, b)
		})
		if len(ids) == 0 {
			p.check("new-identity", "fail", "%s (%s) has no /dev/disk/by-id name yet; probe storage first (needs storage.probe)", n.Name, name)
			return "", false
		}
		return ids[0], true
	}
	p.check("new-present", "fail", "no disk with identity %s is present", name)
	return "", false
}
