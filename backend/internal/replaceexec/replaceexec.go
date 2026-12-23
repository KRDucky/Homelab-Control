// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

// Package replaceexec is the protocol between the broker and hc-storage-replace,
// the M9-2 helper that runs a guided drive replacement. The helper re-plans
// from fresh tool output and the storage graph every time; the broker only
// relays the request, the plan token and the outcome. Commands are the
// planner's command steps and must match a closed grammar.
package replaceexec

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"

	"homelab-control/backend/internal/replaceplan"
)

// ProtocolVersion is the broker <-> hc-storage-replace protocol version.
const ProtocolVersion = 1

// Modes.
const (
	ModeReview = "review"
	ModeApply  = "apply"
)

// Request asks the helper to review or apply one replacement. Apply needs the
// digest the review returned and the new disk's label serial, typed by the
// person who checked the label.
type Request struct {
	Version       int                 `json:"version"`
	Mode          string              `json:"mode"`
	Plan          replaceplan.Request `json:"plan"`
	Digest        string              `json:"digest,omitempty"`
	ConfirmSerial string              `json:"confirm_serial,omitempty"`
}

// StepResult is one command the helper ran.
type StepResult struct {
	Argv     []string `json:"argv"`
	ExitCode int      `json:"exit_code"`
	Output   string   `json:"output,omitempty"`
}

// Result is the helper's answer. Refused means nothing was run; Steps lists
// what ran, in order, and stops at the first non-zero exit.
type Result struct {
	Version  int                `json:"version"`
	Report   replaceplan.Report `json:"report"`
	Commands [][]string         `json:"commands"`
	Digest   string             `json:"digest,omitempty"`
	Refused  string             `json:"refused,omitempty"`
	Steps    []StepResult       `json:"steps,omitempty"`
}

// ErrNotExecutable is a plan that has a step this checkpoint does not run.
var ErrNotExecutable = errors.New("not executable")

// Commands returns the command steps of an accepted plan, in order. The
// partition-table copy (sfdisk) of an md member that is a partition is not
// run by the helper: it is a pipe of two commands, not one closed argv.
func Commands(rep replaceplan.Report) ([][]string, error) {
	if !rep.OK {
		return nil, ErrNotExecutable
	}
	var out [][]string
	for _, s := range rep.Steps {
		if s.Kind != "command" {
			continue
		}
		if len(s.Command) > 0 && s.Command[0] == "sfdisk" {
			return nil, ErrNotExecutable
		}
		if !ValidArgv(s.Command) {
			return nil, ErrNotExecutable
		}
		out = append(out, s.Command)
	}
	if len(out) == 0 {
		return nil, ErrNotExecutable
	}
	return out, nil
}

var (
	byID       = regexp.MustCompile(`^/dev/disk/by-id/[A-Za-z0-9._:+-]+$`)
	devPath    = regexp.MustCompile(`^/dev/[A-Za-z0-9._:+/-]+$`)
	mdDev      = regexp.MustCompile(`^/dev/md[A-Za-z0-9_/-]*$`)
	pool       = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.:-]{0,254}$`)
	vdev       = regexp.MustCompile(`^[A-Za-z0-9/][A-Za-z0-9._:+/-]{0,254}$`)
	mountpoint = regexp.MustCompile(`^/[A-Za-z0-9._@+/-]*$`)
)

// ValidArgv is the closed grammar of the commands hc-storage-replace runs:
//
//	zpool replace <pool> <vdev> /dev/disk/by-id/<new>
//	mdadm /dev/md<X> --add /dev/disk/by-id/<new>
//	mdadm /dev/md<X> --remove /dev/<member>
//	mdadm /dev/md<X> --replace /dev/<member> --with /dev/disk/by-id/<new>
//	btrfs replace start -r /dev/<member> /dev/disk/by-id/<new> /<mountpoint>
//
// Every target names one device; nothing uses -f, --force or a shell.
func ValidArgv(a []string) bool {
	for _, x := range a {
		if strings.Contains(x, "..") || strings.ContainsAny(x, " \t\n\x00") {
			return false
		}
	}
	switch {
	case len(a) == 5 && a[0] == "zpool" && a[1] == "replace":
		return pool.MatchString(a[2]) && vdev.MatchString(a[3]) && !strings.HasPrefix(a[3], "-") && byID.MatchString(a[4])
	case len(a) == 4 && a[0] == "mdadm" && mdDev.MatchString(a[1]) && a[2] == "--add":
		return byID.MatchString(a[3])
	case len(a) == 4 && a[0] == "mdadm" && mdDev.MatchString(a[1]) && a[2] == "--remove":
		return devPath.MatchString(a[3])
	case len(a) == 6 && a[0] == "mdadm" && mdDev.MatchString(a[1]) && a[2] == "--replace" && a[4] == "--with":
		return devPath.MatchString(a[3]) && byID.MatchString(a[5])
	case len(a) == 7 && a[0] == "btrfs" && a[1] == "replace" && a[2] == "start" && a[3] == "-r":
		return devPath.MatchString(a[4]) && byID.MatchString(a[5]) && mountpoint.MatchString(a[6]) && len(a[6]) < 4096
	}
	return false
}

// Digest binds a review to exactly what apply would run: the request, both
// disks' identities and every command.
func Digest(req replaceplan.Request, rep replaceplan.Report, cmds [][]string) string {
	h := sha256.New()
	w := func(s string) { h.Write([]byte(s)); h.Write([]byte{0}) }
	w(req.Technology)
	w(req.Target)
	w(req.Member)
	w(req.New)
	for _, d := range []*replaceplan.Disk{rep.Old, rep.New} {
		if d == nil {
			w("-")
			continue
		}
		w(d.Node)
		w(d.Persistent)
		w(d.Serial)
		w(d.ConfirmWith)
	}
	for _, c := range cmds {
		w(strings.Join(c, "\x01"))
	}
	return hex.EncodeToString(h.Sum(nil))
}
