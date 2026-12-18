// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package dockerinstall

import (
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
)

// Suites lists the releases whose suite was checked on download.docker.com
// (InRelease present, 2026-12-18). Another release uses the distribution's
// packages: HomeControl does not guess a suite and never asks the network
// whether one exists before deciding which key to trust.
var Suites = map[string][]string{
	"debian": {"bookworm", "trixie"},
	"ubuntu": {"jammy", "noble", "resolute", "stonking"},
}

// SuitesVerified is when Suites was last checked.
const SuitesVerified = "2026-12-18"

// Distro is the host release as os-release and the binary's architecture
// describe it.
type Distro struct {
	ID        string `json:"id"`
	VersionID string `json:"version_id,omitempty"`
	Codename  string `json:"codename"`
	Arch      string `json:"arch"`
}

var (
	codenameRE = regexp.MustCompile(`^[a-z][a-z0-9-]{1,31}$`)
	versionRE  = regexp.MustCompile(`^[0-9][0-9.]{0,15}$`)
)

// ParseOSRelease returns ID, VERSION_ID and VERSION_CODENAME (UBUNTU_CODENAME
// as the fallback). Values outside a conservative grammar are dropped.
func ParseOSRelease(text string) Distro {
	var d Distro
	ubuntu := ""
	for _, ln := range strings.Split(text, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(ln), "=")
		if !ok {
			continue
		}
		v = strings.Trim(v, `"'`)
		switch k {
		case "ID":
			d.ID = v
		case "VERSION_ID":
			d.VersionID = v
		case "VERSION_CODENAME":
			d.Codename = v
		case "UBUNTU_CODENAME":
			ubuntu = v
		}
	}
	if d.Codename == "" {
		d.Codename = ubuntu
	}
	if !codenameRE.MatchString(d.Codename) {
		d.Codename = ""
	}
	if !codenameRE.MatchString(d.ID) {
		d.ID = ""
	}
	if !versionRE.MatchString(d.VersionID) {
		d.VersionID = ""
	}
	return d
}

// DebArch maps a Go architecture to the Debian architecture name Docker's
// repository publishes, or "" for one it does not.
func DebArch(goarch string) string {
	switch goarch {
	case "amd64":
		return "amd64"
	case "arm64":
		return "arm64"
	case "arm":
		return "armhf"
	case "ppc64le":
		return "ppc64el"
	case "s390x":
		return "s390x"
	}
	return ""
}

// Supported reports whether HomeControl installs Docker on this distribution
// at all (Debian and Ubuntu, owner 2026-11-20).
func (d Distro) Supported() bool { return (d.ID == "debian" || d.ID == "ubuntu") && d.Codename != "" }

// HasDockerSuite reports whether Docker's repository has a verified suite for
// the release and architecture.
func (d Distro) HasDockerSuite() bool {
	return d.Supported() && d.Arch != "" && slices.Contains(Suites[d.ID], d.Codename)
}

// RepoURI is Docker's repository for the distribution.
func (d Distro) RepoURI() string { return "https://download.docker.com/linux/" + d.ID }

// RenderSources is the one deb822 file HomeControl writes.
func RenderSources(d Distro) string {
	return "# Docker CE from Docker's apt repository. Written by Homelab Control\n" +
		"# (Docker > Install). Key " + FormatFingerprint(PinnedFingerprint) + ".\n" +
		"Types: deb\n" +
		"URIs: " + d.RepoURI() + "\n" +
		"Suites: " + d.Codename + "\n" +
		"Components: stable\n" +
		"Architectures: " + d.Arch + "\n" +
		"Signed-By: " + KeyringPath + "\n"
}

// Entry is one APT source entry that points at Docker's repository, as found
// on the host. URIs are shown without user information.
type Entry struct {
	File          string   `json:"file"`
	Format        string   `json:"format"` // deb822 | one-line
	Types         []string `json:"types"`
	URIs          []string `json:"uris"`
	Suites        []string `json:"suites"`
	Components    []string `json:"components"`
	Architectures []string `json:"architectures,omitempty"`
	SignedBy      string   `json:"signed_by,omitempty"`
	Enabled       bool     `json:"enabled"`
}

// MentionsDocker reports whether APT source text names Docker's host.
func MentionsDocker(text string) bool {
	return strings.Contains(strings.ToLower(text), "download.docker.com")
}

// ParseEntries returns the entries of an APT source file (deb822 when the
// name ends in .sources, one-line otherwise) that point at Docker's host.
func ParseEntries(file, text string) []Entry {
	if strings.HasSuffix(file, ".sources") {
		return parseDeb822(file, text)
	}
	return parseOneLine(file, text)
}

func parseDeb822(file, text string) []Entry {
	var out []Entry
	fields := map[string]string{}
	last := ""
	flush := func() {
		defer func() { fields, last = map[string]string{}, "" }()
		if len(fields) == 0 || !MentionsDocker(fields["uris"]) {
			return
		}
		e := Entry{File: file, Format: "deb822", Types: strings.Fields(fields["types"]),
			URIs: cleanURIs(strings.Fields(fields["uris"])), Suites: strings.Fields(fields["suites"]),
			Components: strings.Fields(fields["components"]), Architectures: strings.Fields(fields["architectures"]),
			SignedBy: strings.TrimSpace(fields["signed-by"]), Enabled: !isNo(fields["enabled"])}
		if strings.Contains(e.SignedBy, "\n") || strings.Contains(e.SignedBy, "BEGIN PGP") {
			e.SignedBy = "(inline key)"
		}
		out = append(out, e)
	}
	for _, ln := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		switch {
		case strings.HasPrefix(ln, "#"):
		case strings.TrimSpace(ln) == "":
			flush()
		case (ln[0] == ' ' || ln[0] == '\t') && last != "":
			fields[last] += "\n" + strings.TrimSpace(ln)
		default:
			k, v, ok := strings.Cut(ln, ":")
			if !ok {
				continue
			}
			last = strings.ToLower(strings.TrimSpace(k))
			fields[last] = strings.TrimSpace(v)
		}
	}
	flush()
	return out
}

func isNo(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "no", "false", "0":
		return true
	}
	return false
}

func parseOneLine(file, text string) []Entry {
	var out []Entry
	for _, ln := range strings.Split(text, "\n") {
		ln = strings.TrimSpace(ln)
		if i := strings.Index(ln, "#"); i >= 0 {
			ln = strings.TrimSpace(ln[:i])
		}
		if ln == "" || !MentionsDocker(ln) {
			continue
		}
		f := strings.Fields(ln)
		e := Entry{File: file, Format: "one-line", Types: []string{f[0]}, Enabled: true}
		f = f[1:]
		if len(f) > 0 && strings.HasPrefix(f[0], "[") {
			var opts []string
			for len(f) > 0 {
				o := f[0]
				f = f[1:]
				opts = append(opts, strings.Trim(o, "[]"))
				if strings.HasSuffix(o, "]") {
					break
				}
			}
			for _, o := range opts {
				k, v, _ := strings.Cut(o, "=")
				switch strings.ToLower(k) {
				case "signed-by":
					e.SignedBy = v
				case "arch":
					e.Architectures = strings.Split(v, ",")
				case "enabled":
					e.Enabled = !isNo(v)
				}
			}
		}
		if len(f) > 0 {
			e.URIs = cleanURIs(f[:1])
		}
		if len(f) > 1 {
			e.Suites = f[1:2]
		}
		if len(f) > 2 {
			e.Components = f[2:]
		}
		out = append(out, e)
	}
	return out
}

// cleanURIs drops user information (a password must never reach the UI).
func cleanURIs(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		u, err := url.Parse(s)
		if err != nil {
			out = append(out, "(unparsable URI)")
			continue
		}
		u.User = nil
		out = append(out, u.String())
	}
	return out
}

// Source states.
const (
	SourceAbsent   = "absent"
	SourceMatching = "matching"
	SourceMismatch = "mismatch"
)

// SourceReport is what the host has for Docker's repository.
type SourceReport struct {
	State   string   `json:"state"`
	File    string   `json:"file,omitempty"` // the matching file, reused as it is
	Entries []Entry  `json:"entries"`
	Reasons []string `json:"reasons,omitempty"`
	// Keyring is the state of /etc/apt/keyrings/docker.asc: absent, matching
	// (Docker's pinned key and nothing else) or other.
	Keyring string `json:"keyring"`
}

// Keyring states.
const (
	KeyringAbsent   = "absent"
	KeyringMatching = "matching"
	KeyringOther    = "other"
)

// FoundFile is one APT source file that mentions Docker's host.
type FoundFile struct {
	Path string
	Text string
}

// Classify decides whether the host's Docker source entries can be reused.
// keyringFor returns the parsed keys of a Signed-By path (nil when the file
// is missing or unreadable). keyring is the state of KeyringPath.
func Classify(d Distro, files []FoundFile, keyringFor func(path string) []Key, keyring string) SourceReport {
	r := SourceReport{State: SourceAbsent, Entries: []Entry{}, Keyring: keyring}
	for _, f := range files {
		es := ParseEntries(f.Path, f.Text)
		switch {
		case len(es) == 0 && MentionsDocker(f.Text):
			r.Reasons = append(r.Reasons, f.Path+" mentions download.docker.com in a form HomeControl does not read.")
		case len(es) == 0 && (f.Path == SourcesPath || f.Path == ListPath):
			r.Reasons = append(r.Reasons, f.Path+" exists but does not configure Docker's repository; it is not overwritten.")
		}
		r.Entries = append(r.Entries, es...)
	}
	if len(r.Entries) == 0 && len(r.Reasons) == 0 {
		return r
	}
	r.State = SourceMismatch
	files2 := map[string]bool{}
	for _, e := range r.Entries {
		files2[e.File] = true
	}
	if len(files2) > 1 {
		r.Reasons = append(r.Reasons, "Docker's repository is configured in more than one file.")
	}
	want := d.RepoURI()
	for _, e := range r.Entries {
		if e.File != SourcesPath && e.File != ListPath {
			r.Reasons = append(r.Reasons, e.File+" configures Docker's repository; HomeControl reuses only "+SourcesPath+" or "+ListPath+".")
		}
		if !e.Enabled {
			r.Reasons = append(r.Reasons, e.File+": the entry is disabled.")
		}
		if !slices.Equal(e.Types, []string{"deb"}) {
			r.Reasons = append(r.Reasons, e.File+": types are "+strings.Join(e.Types, " ")+", not deb.")
		}
		if len(e.URIs) != 1 || strings.TrimSuffix(e.URIs[0], "/") != want {
			r.Reasons = append(r.Reasons, e.File+": the URI is "+strings.Join(e.URIs, " ")+", not "+want+".")
		}
		if !slices.Equal(e.Suites, []string{d.Codename}) {
			r.Reasons = append(r.Reasons, e.File+": the suite is "+strings.Join(e.Suites, " ")+", not "+d.Codename+".")
		}
		if !slices.Equal(e.Components, []string{"stable"}) {
			r.Reasons = append(r.Reasons, e.File+": the components are "+strings.Join(e.Components, " ")+", not stable.")
		}
		if len(e.Architectures) > 0 && !slices.Contains(e.Architectures, d.Arch) {
			r.Reasons = append(r.Reasons, e.File+": the architectures do not include "+d.Arch+".")
		}
		switch {
		case e.SignedBy == "":
			r.Reasons = append(r.Reasons, e.File+": no Signed-By, so any key in APT's global keyrings is trusted for it.")
		case !path.IsAbs(e.SignedBy):
			r.Reasons = append(r.Reasons, e.File+": Signed-By is not a keyring file ("+e.SignedBy+").")
		case !KeyMatches(keyringFor(e.SignedBy)):
			r.Reasons = append(r.Reasons, e.File+": the keyring "+e.SignedBy+" is not exactly Docker's key "+FormatFingerprint(PinnedFingerprint)+".")
		}
	}
	if len(r.Reasons) == 0 {
		r.State, r.File = SourceMatching, r.Entries[0].File
	}
	return r
}
