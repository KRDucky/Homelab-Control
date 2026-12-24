// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package storageapply

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"regexp"
	"strconv"
	"strings"
)

// Persistent ext4 mounts (ADR 0019, kinds fs.mount.ext4 and fs.unmount).
//
// The helper writes one line per mount in /etc/fstab, marked with the
// x-homelab-control option, and has systemd (PID 1) mount it from the unit
// systemd-fstab-generator makes for that line. Lines it did not write are
// never changed.

// ManagedOption marks the fstab lines this helper wrote. mount(8) and systemd
// ignore x- options.
const ManagedOption = "x-homelab-control"

// FstabPath and FstabBackup are the table and the copy taken before each
// change.
const (
	FstabPath   = "/etc/fstab"
	FstabBackup = "/etc/fstab.hc-storage-bak"
)

// mountPathRE: one to three plain components under /mnt or /srv.
var mountPathRE = regexp.MustCompile(`^/(mnt|srv)(/[A-Za-z0-9][A-Za-z0-9._-]{0,63}){1,3}$`)

// ValidMountPath accepts a mount point the helper may create and use.
func ValidMountPath(p string) bool {
	return len(p) <= 200 && mountPathRE.MatchString(p) && !strings.Contains(p, "/..") && !strings.Contains(p, "/./")
}

// MountUnit is the name systemd gives the mount unit of path (systemd-escape
// --path --suffix=mount). Only paths ValidMountPath accepts are passed in, so
// the only characters to escape are '-' and a leading '.' (impossible here).
func MountUnit(path string) string {
	var b strings.Builder
	for i, c := range strings.Trim(path, "/") {
		switch {
		case c == '/':
			b.WriteByte('-')
		case c == '.' && i == 0, !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '.' || c == ':'):
			b.WriteString(`\x` + hex.EncodeToString([]byte(string(c))))
		default:
			b.WriteRune(c)
		}
	}
	return b.String() + ".mount"
}

// mountUnitRE is what the argv grammar accepts as a unit name.
var mountUnitRE = regexp.MustCompile(`^(mnt|srv)(-([A-Za-z0-9_.:]|\\x2d)+){1,3}\.mount$`)

// ext4 superblock: 1024 bytes at byte 1024 of the device.
const (
	superblockOffset = 1024
	superblockSize   = 1024
	ext4Magic        = 0xEF53
)

// Ext4UUID reads the filesystem UUID from an ext4 (or ext2/ext3) superblock
// (the 1024 bytes at device offset 1024). It refuses anything else.
func Ext4UUID(sb []byte) (string, error) {
	if len(sb) < superblockSize {
		return "", errors.New("short superblock")
	}
	if binary.LittleEndian.Uint16(sb[0x38:]) != ext4Magic {
		return "", errors.New("not an ext4 filesystem")
	}
	u := sb[0x68:0x78]
	zero := true
	for _, x := range u {
		zero = zero && x == 0
	}
	if zero {
		return "", errors.New("the filesystem has no UUID")
	}
	h := hex.EncodeToString(u)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32], nil
}

// FstabEntry is one non-comment line of /etc/fstab.
type FstabEntry struct {
	Line    int // 1-based
	Spec    string
	File    string // unescaped (\040 is a space)
	Type    string
	Options []string
}

// Managed reports whether this helper wrote the line.
func (e FstabEntry) Managed() bool {
	for _, o := range e.Options {
		if o == ManagedOption {
			return true
		}
	}
	return false
}

// ParseFstab reads the entries of an fstab. Malformed lines are returned as
// an error: the helper does not edit a table it cannot read.
func ParseFstab(text string) ([]FstabEntry, error) {
	var out []FstabEntry
	for i, raw := range strings.Split(text, "\n") {
		t := strings.TrimSpace(raw)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		f := strings.Fields(t)
		if len(f) < 2 {
			return nil, errors.New("/etc/fstab line " + strconv.Itoa(i+1) + " cannot be read")
		}
		e := FstabEntry{Line: i + 1, Spec: f[0], File: unescapeFstab(f[1])}
		if len(f) > 2 {
			e.Type = f[2]
		}
		if len(f) > 3 {
			e.Options = strings.Split(f[3], ",")
		}
		out = append(out, e)
	}
	return out, nil
}

// unescapeFstab decodes the octal escapes fstab uses (\040 space, \011 tab,
// \012 newline, \134 backslash).
func unescapeFstab(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+4 <= len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// ManagedLine is the fstab line for a mount the helper makes. nofail and the
// device timeout keep the host booting when the disk is missing.
func ManagedLine(uuid, path string, readOnly bool) string {
	opts := "defaults,nofail,x-systemd.device-timeout=10s," + ManagedOption
	if readOnly {
		opts += ",ro"
	}
	return "UUID=" + uuid + " " + path + " ext4 " + opts + " 0 2"
}

// AppendLine adds one line at the end of an fstab.
func AppendLine(text, line string) string {
	if text != "" && !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	return text + line + "\n"
}

// RemoveManaged removes the one managed line for path and returns the new
// table and the removed line. A line for path that this helper did not write,
// more than one line, or none refuses.
func RemoveManaged(text, path string) (string, string, error) {
	entries, err := ParseFstab(text)
	if err != nil {
		return "", "", err
	}
	var hit *FstabEntry
	for i := range entries {
		if entries[i].File != path {
			continue
		}
		if !entries[i].Managed() {
			return "", "", refuse(CodePolicy, "the /etc/fstab line for "+path+" was not written by Homelab Control; it is left as it is")
		}
		if hit != nil {
			return "", "", refuse(CodePolicy, "more than one /etc/fstab line uses "+path)
		}
		hit = &entries[i]
	}
	if hit == nil {
		return "", "", refuse(CodeConflict, "no Homelab Control mount for "+path+" in /etc/fstab")
	}
	lines := strings.Split(text, "\n")
	removed := lines[hit.Line-1]
	lines = append(lines[:hit.Line-1], lines[hit.Line:]...)
	return strings.Join(lines, "\n"), removed, nil
}
