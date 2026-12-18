// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package dockerinstall

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// Install sources.
const (
	SourceDocker = "docker" // Docker's apt repository (primary)
	SourceDistro = "distro" // the distribution's packages (fallback)
)

// DockerPackages are the packages installed from Docker's repository
// (docker-ce-rootless-extras comes along as docker-ce's recommendation).
var DockerPackages = []string{"docker-ce", "docker-ce-cli", "containerd.io", "docker-buildx-plugin", "docker-compose-plugin"}

// DistroPackages are the fallback packages: the distribution's engine and its
// Compose v2 package (Debian 13 calls it docker-compose, Ubuntu
// docker-compose-v2).
func DistroPackages(id string) []string {
	if id == "ubuntu" {
		return []string{"docker.io", "docker-compose-v2"}
	}
	return []string{"docker.io", "docker-compose"}
}

// Packages returns the package set of a source.
func Packages(source, id string) []string {
	if source == SourceDocker {
		return slices.Clone(DockerPackages)
	}
	return DistroPackages(id)
}

// ConflictPackages are the distribution packages Docker's documentation says
// to remove, plus the split-out pieces the distributions ship with docker.io
// (docker-cli on Debian, docker-buildx on Ubuntu). A switch to Docker's
// packages may remove these and nothing else.
var ConflictPackages = []string{"docker.io", "docker-doc", "docker-compose", "docker-compose-v2", "podman-docker",
	"containerd", "runc", "docker-cli", "docker-buildx"}

// installable is every name an install target may carry.
var installable = map[string]bool{"docker-ce": true, "docker-ce-cli": true, "containerd.io": true,
	"docker-buildx-plugin": true, "docker-compose-plugin": true, "docker.io": true, "docker-compose": true, "docker-compose-v2": true}

// versionRE2 is a Debian version (epoch, upstream, revision), no option-like start.
var versionRE2 = regexp.MustCompile(`^[0-9][A-Za-z0-9.+~:-]{0,127}$`)

// ValidVersion reports whether v is a plausible Debian version string.
func ValidVersion(v string) bool { return versionRE2.MatchString(v) && !strings.Contains(v, "..") }

// ValidTarget accepts "name=version" for a package HomeControl may install.
// The runner and the broker both call it; an install argv holds nothing else.
func ValidTarget(t string) bool {
	name, ver, ok := strings.Cut(t, "=")
	return ok && installable[name] && ValidVersion(ver)
}

// ValidPackageName accepts a bare installable package name (policy queries).
func ValidPackageName(name string) bool { return installable[name] }

// Change is one line of an `apt-get --simulate` transcript.
type Change struct {
	Action  string `json:"action"` // install | upgrade | downgrade | reinstall | remove
	Package string `json:"package"`
	Old     string `json:"old_version,omitempty"`
	Version string `json:"version,omitempty"`
	Release string `json:"release,omitempty"` // APT's release label, e.g. "Docker CE:trixie"
	Arch    string `json:"arch,omitempty"`
}

var (
	instRE = regexp.MustCompile(`^Inst (\S+) (?:\[(\S+)\] )?\((\S+) (.*) \[(\S+)\]\)`)
	remvRE = regexp.MustCompile(`^(Remv|Purg) (\S+)(?: \[(\S+)\])?`)
)

// ParseSimulation reads the Inst/Remv lines of `apt-get --simulate`. Conf
// lines repeat Inst and are skipped. ok is false when an Inst or Remv line
// does not parse, so an unexpected transcript is refused, not half-read.
func ParseSimulation(out string) (changes []Change, ok bool) {
	ok = true
	for _, ln := range strings.Split(out, "\n") {
		switch {
		case strings.HasPrefix(ln, "Inst "):
			m := instRE.FindStringSubmatch(ln)
			if m == nil {
				ok = false
				continue
			}
			c := Change{Action: "install", Package: m[1], Old: m[2], Version: m[3], Release: m[4], Arch: m[5]}
			if c.Old != "" {
				c.Action = "upgrade"
				if CompareVersions(c.Version, c.Old) < 0 {
					c.Action = "downgrade"
				} else if c.Version == c.Old {
					c.Action = "reinstall"
				}
			}
			changes = append(changes, c)
		case strings.HasPrefix(ln, "Remv "), strings.HasPrefix(ln, "Purg "):
			m := remvRE.FindStringSubmatch(ln)
			if m == nil {
				ok = false
				continue
			}
			changes = append(changes, Change{Action: "remove", Package: m[2], Old: m[3]})
		}
	}
	return changes, ok
}

// Candidate is one package's `apt-cache policy` answer.
type Candidate struct {
	Package   string   `json:"package"`
	Installed string   `json:"installed,omitempty"`
	Candidate string   `json:"candidate,omitempty"`
	Sources   []string `json:"sources,omitempty"` // "URI suite/component" of the candidate version
}

var (
	policyVerRE = regexp.MustCompile(`^ (?:\*\*\*| {3}) (\S+) (-?[0-9]+)$`)
	policySrcRE = regexp.MustCompile(`^ {8}(-?[0-9]+) (\S+)(?: (\S+))?`)
)

// ParsePolicy reads `apt-cache policy pkg...` output.
func ParsePolicy(out string) map[string]Candidate {
	res := map[string]Candidate{}
	var cur *Candidate
	curVer := ""
	save := func() {
		if cur != nil {
			res[cur.Package] = *cur
		}
	}
	for _, ln := range strings.Split(out, "\n") {
		switch {
		case ln != "" && ln[0] != ' ' && strings.HasSuffix(ln, ":"):
			save()
			cur, curVer = &Candidate{Package: strings.TrimSuffix(ln, ":")}, ""
		case cur == nil:
		case strings.HasPrefix(ln, "  Installed: "):
			if v := strings.TrimSpace(strings.TrimPrefix(ln, "  Installed: ")); v != "(none)" {
				cur.Installed = v
			}
		case strings.HasPrefix(ln, "  Candidate: "):
			if v := strings.TrimSpace(strings.TrimPrefix(ln, "  Candidate: ")); v != "(none)" {
				cur.Candidate = v
			}
		default:
			if m := policyVerRE.FindStringSubmatch(ln); m != nil {
				curVer = m[1]
				continue
			}
			if m := policySrcRE.FindStringSubmatch(ln); m != nil && curVer != "" && curVer == cur.Candidate && m[2] != "/var/lib/dpkg/status" {
				cur.Sources = append(cur.Sources, strings.TrimSpace(m[2]+" "+m[3]))
			}
		}
	}
	save()
	return res
}

// FromDockerRepo reports whether the candidate is offered by Docker's
// repository for this release ("URI codename/stable").
func (c Candidate) FromDockerRepo(d Distro) bool {
	return slices.Contains(c.Sources, d.RepoURI()+" "+d.Codename+"/stable")
}

// OnlyOffDocker reports whether no source of the candidate is Docker's host.
func (c Candidate) OnlyOffDocker() bool {
	for _, s := range c.Sources {
		if MentionsDocker(s) {
			return false
		}
	}
	return len(c.Sources) > 0
}

// Installed is one package dpkg reports as installed.
type Installed struct {
	Package string `json:"package"`
	Version string `json:"version"`
}

// ReadDpkgStatus returns the installed packages among names from a dpkg
// status file (streamed: the file is several MiB).
func ReadDpkgStatus(r io.Reader, names []string) (map[string]string, error) {
	want := map[string]bool{}
	for _, n := range names {
		want[n] = true
	}
	out := map[string]string{}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	pkg, ver, status := "", "", ""
	flush := func() {
		if want[pkg] && strings.HasSuffix(status, " installed") && !strings.Contains(status, "not-installed") {
			out[pkg] = ver
		}
		pkg, ver, status = "", "", ""
	}
	for sc.Scan() {
		ln := sc.Text()
		switch {
		case ln == "":
			flush()
		case strings.HasPrefix(ln, "Package: "):
			pkg = strings.TrimSpace(ln[len("Package: "):])
		case strings.HasPrefix(ln, "Version: "):
			ver = strings.TrimSpace(ln[len("Version: "):])
		case strings.HasPrefix(ln, "Status: "):
			status = strings.TrimSpace(ln[len("Status: "):])
		}
	}
	flush()
	return out, sc.Err()
}

// AllPackageNames is every name the status read looks at.
func AllPackageNames() []string {
	names := append(slices.Clone(DockerPackages), "docker-ce-rootless-extras")
	for _, p := range ConflictPackages {
		if !slices.Contains(names, p) {
			names = append(names, p)
		}
	}
	return names
}

// Digest is a stable SHA-256 over parts (plan state binding).
func Digest(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// ChangesDigest is the canonical digest of a simulated transaction.
func ChangesDigest(cs []Change) string {
	lines := make([]string, 0, len(cs))
	for _, c := range cs {
		lines = append(lines, c.Action+" "+c.Package+" "+c.Old+" "+c.Version+" "+c.Release+" "+c.Arch)
	}
	sort.Strings(lines)
	return Digest(lines...)
}

// CompareVersions compares two Debian versions (deb-version(7)): epoch, then
// upstream version, then revision, each with dpkg's character ordering.
func CompareVersions(a, b string) int {
	ea, ra := splitEpoch(a)
	eb, rb := splitEpoch(b)
	if c := cmpNum(ea, eb); c != 0 {
		return c
	}
	ua, va := splitRev(ra)
	ub, vb := splitRev(rb)
	if c := cmpPart(ua, ub); c != 0 {
		return c
	}
	return cmpPart(va, vb)
}

func splitEpoch(v string) (string, string) {
	if e, r, ok := strings.Cut(v, ":"); ok {
		return e, r
	}
	return "0", v
}

func splitRev(v string) (string, string) {
	if i := strings.LastIndex(v, "-"); i >= 0 {
		return v[:i], v[i+1:]
	}
	return v, "0"
}

func cmpNum(a, b string) int {
	a, b = strings.TrimLeft(a, "0"), strings.TrimLeft(b, "0")
	if len(a) != len(b) {
		if len(a) < len(b) {
			return -1
		}
		return 1
	}
	return strings.Compare(a, b)
}

func order(c byte) int {
	switch {
	case c == '~':
		return -1
	case c >= '0' && c <= '9':
		return 0
	case c == 0:
		return 0
	case (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z'):
		return int(c)
	default:
		return int(c) + 256
	}
}

func cmpPart(a, b string) int {
	for a != "" || b != "" {
		for (a != "" && !isDigit(a[0])) || (b != "" && !isDigit(b[0])) {
			var ca, cb byte
			if a != "" && !isDigit(a[0]) {
				ca = a[0]
			}
			if b != "" && !isDigit(b[0]) {
				cb = b[0]
			}
			if oa, ob := order(ca), order(cb); oa != ob {
				if oa < ob {
					return -1
				}
				return 1
			}
			if a != "" && !isDigit(a[0]) {
				a = a[1:]
			}
			if b != "" && !isDigit(b[0]) {
				b = b[1:]
			}
		}
		na, nb := leadingDigits(a), leadingDigits(b)
		if c := cmpNum(na, nb); c != 0 {
			return c
		}
		a, b = a[len(na):], b[len(nb):]
	}
	return 0
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func leadingDigits(s string) string {
	i := 0
	for i < len(s) && isDigit(s[i]) {
		i++
	}
	return s[:i]
}
