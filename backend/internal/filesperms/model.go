// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

// Package filesperms is the M12-2 ownership and permission engine (owner
// 2026-12-18: "Let HomeControl run Chown and Chmod"): the closed request
// model and its validation, shared by hc-api, the broker and the opt-in
// hc-files-perms helper. The walk itself is in package walk, which only the
// helper (holding CAP_CHOWN and CAP_FOWNER) links.
//
// Rules:
//   - targets are {root, path} selections under the file manager's
//     configured roots (/etc/homelab-control/files.json), re-resolved by the
//     helper; a caller never supplies a host path;
//   - every path component is opened with O_NOFOLLOW, so a symlink is never
//     followed, in the selection or in the tree;
//   - protected system paths are refused (Protected);
//   - changes are made through file descriptors (fchownat with AT_EMPTY_PATH,
//     fchmod, and chmod of /proc/self/fd/N for O_PATH descriptors) after the
//     descriptor's device and inode are compared with the scanned entry;
//   - recursive walks do not cross a mount point unless the plan says so;
//   - there is no rollback: results report changed, skipped and failed counts.
package filesperms

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strconv"
	"strings"
)

// ProtocolVersion is the helper request/response version.
const ProtocolVersion = 1

// Helper actions.
const (
	// ActionScan is read-only: it walks each target and counts what a change
	// would do. Check and plan use it.
	ActionScan = "scan"
	// ActionApply changes owner, group and mode of the targets.
	ActionApply = "apply"
	// ActionDirScan is read-only: it reports which planned directories exist.
	ActionDirScan = "dirscan"
	// ActionMkdir creates the missing planned directories with their owner
	// and mode. Existing directories are never changed.
	ActionMkdir = "mkdir"
)

// Limits.
const (
	MaxTargets = 32
	MaxDirs    = 48
	// MaxEntries bounds one request's walk across all targets. A larger tree
	// is refused at scan time (choose a narrower selection).
	MaxEntries  = 250000
	MaxGroups   = 64
	MaxFailures = 20
	MaxDepth    = 128
	maxRelBytes = 4096
)

// Refusal codes in reports. They are stable API values.
const (
	RefuseUnknownRoot  = "unknown_root"
	RefuseBadPath      = "bad_path"
	RefuseProtected    = "protected_path"
	RefuseContains     = "contains_protected_path"
	RefuseSymlink      = "symlink"
	RefuseHardlink     = "hard_link"
	RefuseNotFound     = "not_found"
	RefuseNotDirectory = "not_directory"
	RefuseTooLarge     = "too_many_entries"
	RefuseStale        = "changed_since_plan"
	RefuseUnreadable   = "unreadable"
	RefuseSpecial      = "special_file"
)

// Skip reasons counted in reports.
const (
	SkipSymlink     = "symlink"
	SkipHardlink    = "hard_link"
	SkipOtherOwner  = "other_owner"
	SkipMount       = "mount_point"
	SkipPrivateFile = "private_file"
	SkipSpecial     = "special_file"
	SkipProtected   = "protected_path"
	SkipTooDeep     = "too_deep"
)

// Mode is a permission mode serialised as an octal string ("0750", "2775").
type Mode uint32

// ParseMode accepts 3 or 4 octal digits. Set-user-ID and any write bit for
// "other" are refused (777-free, owner 2026-12-18 "docker safe perms").
func ParseMode(s string) (Mode, error) {
	if len(s) < 3 || len(s) > 4 {
		return 0, errors.New("mode must be 3 or 4 octal digits, for example 0750 or 2775")
	}
	v, err := strconv.ParseUint(s, 8, 32)
	if err != nil || v > 0o7777 {
		return 0, errors.New("mode must be 3 or 4 octal digits, for example 0750 or 2775")
	}
	if v&0o4000 != 0 {
		return 0, errors.New("set-user-ID modes are not set by Homelab Control")
	}
	if v&0o002 != 0 {
		return 0, errors.New("modes that let every user write (for example 777 or 666) are not set; use a shared group and 2775 or 664")
	}
	return Mode(v), nil
}

func (m Mode) String() string { return fmt.Sprintf("%04o", uint32(m)) }

func (m Mode) MarshalJSON() ([]byte, error) { return json.Marshal(m.String()) }

func (m *Mode) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return errors.New("mode must be a string such as \"0750\"")
	}
	v, err := ParseMode(s)
	if err != nil {
		return err
	}
	*m = v
	return nil
}

// MaxID is the largest usable Linux UID/GID ((uid_t)-1 means "no change").
const MaxID uint32 = 4294967294

// Target is one ownership/permission change, selected as {root, path}.
type Target struct {
	Root string `json:"root"`
	Path string `json:"path"`
	// UID and GID are the new owner and group; nil leaves that field alone.
	UID *uint32 `json:"uid,omitempty"`
	GID *uint32 `json:"gid,omitempty"`
	// DirMode applies to directories, FileMode to regular files; nil leaves
	// modes alone. A file keeps execute bits it already has for the classes
	// FileMode lets read.
	DirMode  *Mode `json:"dirMode,omitempty"`
	FileMode *Mode `json:"fileMode,omitempty"`
	// Recursive walks the whole tree; otherwise only the selected entry.
	Recursive bool `json:"recursive"`
	// CrossMounts lets a recursive walk enter a mount point inside the tree.
	CrossMounts bool `json:"crossMounts"`
	// IncludeOtherOwners also changes entries owned by another non-root UID
	// (by default they are treated as deliberate, for example a database's
	// own user, and skipped with their subtree).
	IncludeOtherOwners bool `json:"includeOtherOwners"`
	// KeepPrivateFiles skips files named .env and homecontrol.json.
	KeepPrivateFiles bool `json:"keepPrivateFiles"`
	// Expect is the scan's state for the selected entry (apply only). A
	// different device, inode, owner or mode refuses the target.
	Expect string `json:"expect,omitempty"`
}

// DirSpec is one directory onboarding creates when it is missing.
type DirSpec struct {
	Root string `json:"root"`
	Path string `json:"path"`
	UID  uint32 `json:"uid"`
	GID  uint32 `json:"gid"`
	Mode Mode   `json:"mode"`
}

// Request is one helper call.
type Request struct {
	Version int       `json:"version"`
	Action  string    `json:"action"`
	Targets []Target  `json:"targets,omitempty"`
	Dirs    []DirSpec `json:"dirs,omitempty"`
}

// Group is a first-level directory inside a recursive target (for example
// one project's config folder) with its own counts.
type Group struct {
	Name    string `json:"name"`
	Owner   string `json:"owner"`
	Entries int    `json:"entries"`
	Change  int    `json:"change"`
	Skipped int    `json:"skipped"`
}

// TargetReport is the scan or apply result of one target. Paths are the
// caller's relative selections; host paths never appear.
type TargetReport struct {
	Root    string `json:"root"`
	Path    string `json:"path"`
	Refused string `json:"refused,omitempty"`
	Kind    string `json:"kind,omitempty"` // "directory" or "file"
	// Owner and Mode of the selected entry before any change.
	Owner string `json:"owner,omitempty"`
	Mode  string `json:"mode,omitempty"`
	State string `json:"state,omitempty"`
	// Entries counts every entry looked at, including skipped ones.
	Entries     int            `json:"entries"`
	Match       int            `json:"match"`
	Change      int            `json:"change"`
	Bytes       int64          `json:"bytes"`
	Skipped     map[string]int `json:"skipped"`
	MountPoints int            `json:"mountPoints"`
	Groups      []Group        `json:"groups"`
	// Apply only.
	Changed     int      `json:"changed"`
	Failed      int      `json:"failed"`
	Partial     bool     `json:"partial"`
	FailedPaths []string `json:"failedPaths"`
}

// DirReport is the dirscan or mkdir result of one planned directory.
type DirReport struct {
	Root    string `json:"root"`
	Path    string `json:"path"`
	Refused string `json:"refused,omitempty"`
	Exists  bool   `json:"exists"`
	// Missing counts path components that do not exist yet.
	Missing int    `json:"missing"`
	Owner   string `json:"owner,omitempty"`
	Mode    string `json:"mode,omitempty"`
	// Device is the major:minor of the directory, or of its nearest existing
	// parent, for the one-filesystem check of the data tree.
	Device string `json:"device,omitempty"`
	// Matches is true when an existing directory already has the planned
	// owner and mode (it is never changed either way).
	Matches bool `json:"matches"`
	// Mkdir only.
	Created  int  `json:"created"`
	Failed   bool `json:"failed"`
	Verified bool `json:"verified"`
}

// Result is the helper's answer.
type Result struct {
	Version int            `json:"version"`
	Error   string         `json:"error,omitempty"`
	Targets []TargetReport `json:"targets,omitempty"`
	Dirs    []DirReport    `json:"dirs,omitempty"`
}

var rootIDRE = func(s string) bool {
	if len(s) == 0 || len(s) > 32 || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

// ValidRootID matches the file manager's root id syntax.
func ValidRootID(s string) bool { return rootIDRE(s) }

// CleanRel validates a relative selection ("" or "." is the root itself).
func CleanRel(p string) (string, error) {
	if p == "" || p == "." {
		return ".", nil
	}
	if len(p) > maxRelBytes || strings.ContainsAny(p, "\x00\\") || strings.HasPrefix(p, "/") || strings.Contains(p, "//") {
		return "", errors.New("path must be a relative path inside the root")
	}
	p = strings.TrimSuffix(p, "/")
	for _, c := range strings.Split(p, "/") {
		if c == "" || c == "." || c == ".." {
			return "", errors.New("path must be a relative path inside the root")
		}
	}
	if path.Clean(p) != p {
		return "", errors.New("path must be a relative path inside the root")
	}
	return p, nil
}

// ValidateTarget checks one target's fields (not the filesystem).
func ValidateTarget(t Target, apply bool) error {
	if !ValidRootID(t.Root) {
		return errors.New("root must be a configured file root id")
	}
	if _, err := CleanRel(t.Path); err != nil {
		return err
	}
	if t.UID == nil && t.GID == nil && t.DirMode == nil && t.FileMode == nil {
		return errors.New("choose an owner, a group or a mode to set")
	}
	for _, id := range []*uint32{t.UID, t.GID} {
		if id != nil && *id > MaxID {
			return fmt.Errorf("owner and group IDs must be between 0 and %d", MaxID)
		}
	}
	for _, m := range []*Mode{t.DirMode, t.FileMode} {
		if m != nil {
			if _, err := ParseMode(m.String()); err != nil {
				return err
			}
		}
	}
	if t.FileMode != nil && *t.FileMode&0o7000 != 0 {
		return errors.New("file modes cannot carry set-group-ID or sticky bits")
	}
	if apply && t.Expect == "" {
		return errors.New("apply needs the scanned state of every target")
	}
	if !apply && t.Expect != "" {
		return errors.New("a scan does not take a scanned state")
	}
	return nil
}

// ValidateDir checks one directory spec's fields.
func ValidateDir(d DirSpec) error {
	if !ValidRootID(d.Root) {
		return errors.New("root must be a configured file root id")
	}
	if _, err := CleanRel(d.Path); err != nil {
		return err
	}
	if d.UID == 0 || d.GID == 0 || d.UID > MaxID || d.GID > MaxID {
		return errors.New("directories are created for a non-root UID and GID")
	}
	if _, err := ParseMode(d.Mode.String()); err != nil {
		return err
	}
	return nil
}

// Validate checks a whole request before anything is opened.
func Validate(r Request) error {
	if r.Version != ProtocolVersion {
		return errors.New("protocol version")
	}
	switch r.Action {
	case ActionScan, ActionApply:
		if len(r.Targets) == 0 || len(r.Targets) > MaxTargets || len(r.Dirs) != 0 {
			return fmt.Errorf("between 1 and %d targets are needed", MaxTargets)
		}
		for _, t := range r.Targets {
			if err := ValidateTarget(t, r.Action == ActionApply); err != nil {
				return err
			}
		}
	case ActionDirScan, ActionMkdir:
		if len(r.Dirs) == 0 || len(r.Dirs) > MaxDirs || len(r.Targets) != 0 {
			return fmt.Errorf("between 1 and %d directories are needed", MaxDirs)
		}
		for _, d := range r.Dirs {
			if err := ValidateDir(d); err != nil {
				return err
			}
		}
	default:
		return errors.New("unknown action")
	}
	return nil
}

// TargetDigest binds a target's requested change (not its scanned state).
func TargetDigest(t Target) string {
	t.Expect = ""
	b, _ := json.Marshal(t)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// protectedTrees are refused as targets and as directories to create, with
// everything inside them; a recursive target may not contain them either.
var protectedTrees = []string{
	"/bin", "/boot", "/dev", "/etc", "/lib", "/lib32", "/lib64", "/libx32", "/proc", "/root", "/run", "/sbin",
	"/snap", "/sys", "/usr", "/home",
	"/var/lib/docker", "/var/lib/containerd", "/var/lib/containers", "/var/lib/homelab-control",
	"/var/lib/dpkg", "/var/lib/apt", "/var/lib/rpm", "/var/lib/pacman", "/var/lib/systemd", "/var/log", "/var/cache",
	"/var/spool", "/var/lib/snapd", "/lost+found",
}

// protectedParents are shared parent folders: changing one itself (or
// everything in it) is refused, but a folder inside one (/srv/appdata,
// /mnt/pool/media) is allowed. Other first-level folders, such as a TRaSH
// style /data, are allowed.
var protectedParents = []string{"/", "/var", "/var/lib", "/srv", "/mnt", "/media", "/opt", "/tmp", "/var/tmp"}

// ProtectedTrees returns the protected system trees (documentation, tests).
func ProtectedTrees() []string { return append([]string(nil), protectedTrees...) }

// ProtectedParents returns the shared parent folders that are refused
// themselves but whose subfolders are allowed.
func ProtectedParents() []string { return append([]string(nil), protectedParents...) }

// Protected reports why an absolute, canonical host path may not be changed:
// it is a shared parent folder (/, /var, /srv, /mnt, /media, /opt, /tmp), inside a
// protected system tree, or (recursive) a parent of one. "" means allowed.
func Protected(abs string, recursive bool) string {
	if abs == "" || abs[0] != '/' {
		return RefuseBadPath
	}
	abs = path.Clean(abs)
	for _, p := range protectedParents {
		if abs == p {
			return RefuseProtected
		}
	}
	for _, p := range protectedTrees {
		if abs == p || strings.HasPrefix(abs, p+"/") {
			return RefuseProtected
		}
		if recursive && strings.HasPrefix(p, abs+"/") {
			return RefuseContains
		}
	}
	return ""
}

// FileModeFor returns the mode a regular file gets: want, plus the execute
// bits the file already has for classes that want lets read.
func FileModeFor(want Mode, cur uint32) uint32 {
	w := uint32(want) & 0o777
	var x uint32
	if w&0o400 != 0 {
		x |= 0o100
	}
	if w&0o040 != 0 {
		x |= 0o010
	}
	if w&0o004 != 0 {
		x |= 0o001
	}
	return w | (cur & x)
}

// FormatOwner is "uid:gid".
func FormatOwner(uid, gid uint32) string { return fmt.Sprintf("%d:%d", uid, gid) }
