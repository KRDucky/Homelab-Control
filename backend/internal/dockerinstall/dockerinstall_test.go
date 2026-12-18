// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package dockerinstall

import (
	"bytes"
	"encoding/base64"
	"os"
	"strings"
	"testing"
)

func shippedKey(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("../../../packaging/common/keys/docker.asc")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestShippedKeyIsPinned(t *testing.T) {
	b := shippedKey(t)
	if err := CheckShippedKey(b); err != nil {
		t.Fatal(err)
	}
	keys, err := ParseKeys(b)
	if err != nil || len(keys) != 1 || keys[0].Fingerprint != PinnedFingerprint || len(keys[0].Subkeys) != 1 || keys[0].Subkeys[0] != SigningSubkey {
		t.Fatalf("%+v %v", keys, err)
	}
	if FormatFingerprint(PinnedFingerprint) != "9DC8 5822 9FC7 DD38 854A E2D8 8D81 803C 0EBF CD88" {
		t.Fatal(FormatFingerprint(PinnedFingerprint))
	}
}

// binaryKey returns the dearmored key (as Docker's older instructions stored it).
func binaryKey(t *testing.T) []byte {
	raw, err := dearmor(string(shippedKey(t)))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestBinaryKeyringMatches(t *testing.T) {
	keys, err := ParseKeys(binaryKey(t))
	if err != nil || !KeyMatches(keys) {
		t.Fatalf("%+v %v", keys, err)
	}
}

// TestWrongKeysRefused covers the "wrong key fingerprint" negative path: a
// changed byte, a second key appended to the keyring, a truncated file and
// unrelated data are never accepted as Docker's key.
func TestWrongKeysRefused(t *testing.T) {
	good := shippedKey(t)
	raw := binaryKey(t)

	// One byte of key material changed (CRC recomputed so only the fingerprint differs).
	mut := bytes.Clone(raw)
	mut[20] ^= 0x01
	armored := armor(mut)
	if err := CheckShippedKey(armored); err == nil {
		t.Error("changed key accepted as shipped key")
	}
	if keys, err := ParseKeys(armored); err != nil || KeyMatches(keys) {
		t.Errorf("changed key: %+v %v", keys, err)
	}
	// Docker's key twice (a second primary key): Signed-By would trust both.
	if keys, err := ParseKeys(append(bytes.Clone(raw), raw...)); err != nil || len(keys) != 2 || KeyMatches(keys) {
		t.Errorf("two keys: %+v %v", keys, err)
	}
	// Armor CRC mismatch.
	bad := bytes.Replace(good, []byte("\n="), []byte("\n=AAAA\n=x"), 1)
	if _, err := ParseKeys(bad); err == nil {
		t.Error("bad CRC accepted")
	}
	for _, b := range [][]byte{nil, []byte("hello"), raw[:40], good[:200], append(bytes.Clone(raw), 0x01)} {
		if keys, err := ParseKeys(b); err == nil && KeyMatches(keys) {
			t.Errorf("garbage accepted: %q", b)
		}
	}
	// Same key, extra trailing whitespace: the file digest pin refuses it as the shipped key.
	if err := CheckShippedKey(append(bytes.Clone(good), '\n')); err == nil {
		t.Error("shipped key with another digest accepted")
	}
}

func armor(raw []byte) []byte {
	c := crc24(raw)
	return []byte(armorBegin + "\n\n" + base64.StdEncoding.EncodeToString(raw) + "\n=" +
		base64.StdEncoding.EncodeToString([]byte{byte(c >> 16), byte(c >> 8), byte(c)}) + "\n" + armorEnd + "\n")
}

var trixie = Distro{ID: "debian", Codename: "trixie", Arch: "amd64"}

func TestParseOSReleaseAndSuites(t *testing.T) {
	d := ParseOSRelease("PRETTY_NAME=\"Ubuntu\"\nID=ubuntu\nVERSION_ID=\"26.10\"\nVERSION_CODENAME=stonking\n")
	d.Arch = DebArch("amd64")
	if d.ID != "ubuntu" || d.Codename != "stonking" || d.VersionID != "26.10" || !d.HasDockerSuite() {
		t.Fatalf("%+v", d)
	}
	for _, d := range []Distro{{ID: "debian", Codename: "forky", Arch: "amd64"}, {ID: "fedora", Codename: "x", Arch: "amd64"},
		{ID: "ubuntu", Codename: "noble", Arch: ""}, {ID: "debian", Codename: "", Arch: "amd64"}} {
		if d.HasDockerSuite() {
			t.Errorf("%+v has no verified Docker suite", d)
		}
	}
	if d := ParseOSRelease("ID=debian\nVERSION_CODENAME=\"$(id)\"\n"); d.Codename != "" {
		t.Errorf("hostile codename kept: %+v", d)
	}
	if DebArch("arm") != "armhf" || DebArch("ppc64le") != "ppc64el" || DebArch("riscv64") != "" {
		t.Error("arch map")
	}
}

func TestRenderAndClassify(t *testing.T) {
	keys, _ := ParseKeys(shippedKey(t))
	kr := func(p string) []Key {
		if p == KeyringPath || p == "/usr/share/keyrings/docker.gpg" {
			return keys
		}
		return nil
	}
	ours := RenderSources(trixie)
	if !strings.Contains(ours, "URIs: https://download.docker.com/linux/debian\nSuites: trixie\nComponents: stable\nArchitectures: amd64\nSigned-By: /etc/apt/keyrings/docker.asc\n") {
		t.Fatal(ours)
	}
	if r := Classify(trixie, nil, kr, KeyringAbsent); r.State != SourceAbsent {
		t.Fatalf("%+v", r)
	}
	// The owner's MediaMouse layout (Ubuntu 26.10) and our own output both match.
	mm := "Types: deb\nURIs: https://download.docker.com/linux/ubuntu\nSuites: stonking\nComponents: stable\nArchitectures: amd64\nSigned-By: /etc/apt/keyrings/docker.asc\n"
	ub := Distro{ID: "ubuntu", Codename: "stonking", Arch: "amd64"}
	if r := Classify(ub, []FoundFile{{SourcesPath, mm}}, kr, KeyringMatching); r.State != SourceMatching || r.File != SourcesPath {
		t.Fatalf("%+v", r)
	}
	if r := Classify(trixie, []FoundFile{{SourcesPath, ours}}, kr, KeyringMatching); r.State != SourceMatching {
		t.Fatalf("%+v", r)
	}
	// Docker's older one-line layout with a dearmored keyring.
	list := "deb [arch=amd64 signed-by=/usr/share/keyrings/docker.gpg] https://download.docker.com/linux/debian trixie stable\n"
	if r := Classify(trixie, []FoundFile{{ListPath, list}}, kr, KeyringAbsent); r.State != SourceMatching || r.File != ListPath {
		t.Fatalf("%+v", r)
	}
	mismatches := map[string][]FoundFile{
		"wrong key":        {{SourcesPath, strings.Replace(ours, KeyringPath, "/etc/apt/keyrings/other.asc", 1)}},
		"no signed-by":     {{ListPath, "deb https://download.docker.com/linux/debian trixie stable\n"}},
		"wrong suite":      {{SourcesPath, strings.Replace(ours, "Suites: trixie", "Suites: bookworm", 1)}},
		"test channel":     {{SourcesPath, strings.Replace(ours, "Components: stable", "Components: stable test", 1)}},
		"ubuntu uri":       {{SourcesPath, strings.Replace(ours, "linux/debian", "linux/ubuntu", 1)}},
		"http mirror":      {{SourcesPath, strings.Replace(ours, "https://download.docker.com", "http://mirror.example/download.docker.com", 1)}},
		"deb-src":          {{SourcesPath, strings.Replace(ours, "Types: deb", "Types: deb deb-src", 1)}},
		"disabled":         {{SourcesPath, ours + "Enabled: no\n"}},
		"other arch":       {{SourcesPath, strings.Replace(ours, "Architectures: amd64", "Architectures: arm64", 1)}},
		"other file":       {{"/etc/apt/sources.list.d/archive_uri-https_download_docker_com_linux_debian-trixie.list", list}},
		"two files":        {{SourcesPath, ours}, {ListPath, list}},
		"inline key":       {{SourcesPath, strings.Replace(ours, "Signed-By: /etc/apt/keyrings/docker.asc", "Signed-By:\n -----BEGIN PGP PUBLIC KEY BLOCK-----\n .\n x", 1)}},
		"empty own file":   {{SourcesPath, "# nothing here\n"}},
		"unreadable":       {{SourcesPath, "unreadable download.docker.com"}},
		"fingerprint form": {{SourcesPath, strings.Replace(ours, "Signed-By: /etc/apt/keyrings/docker.asc", "Signed-By: "+PinnedFingerprint, 1)}},
	}
	for name, files := range mismatches {
		r := Classify(trixie, files, kr, KeyringMatching)
		if r.State != SourceMismatch || len(r.Reasons) == 0 {
			t.Errorf("%s: %+v", name, r)
		}
	}
	// User information never reaches the report.
	r := Classify(trixie, []FoundFile{{ListPath, "deb [signed-by=/etc/apt/keyrings/docker.asc] https://user:secret@download.docker.com/linux/debian trixie stable\n"}}, kr, KeyringMatching)
	if strings.Contains(strings.Join(r.Entries[0].URIs, " ")+strings.Join(r.Reasons, " "), "secret") {
		t.Fatalf("password leaked: %+v", r)
	}
}

const simSwitch = `NOTE: This is only a simulation!
Reading package lists...
Remv docker.io [26.1.5+dfsg1-9+b9]
Remv containerd [1.7.24~ds1-6+b4]
Remv runc [1.1.15+ds1-2+b4]
Inst containerd.io (2.2.1-1~debian.13~trixie Docker CE:trixie [amd64])
Inst docker-ce-cli (5:29.1.3-1~debian.13~trixie Docker CE:trixie [amd64])
Inst docker-ce (5:29.1.3-1~debian.13~trixie Docker CE:trixie [amd64])
Inst docker-buildx-plugin (0.30.1-1~debian.13~trixie Docker CE:trixie [amd64])
Inst docker-ce-rootless-extras (5:29.1.3-1~debian.13~trixie Docker CE:trixie [amd64])
Inst docker-compose-plugin (2.40.3-1~debian.13~trixie Docker CE:trixie [amd64])
Inst libslirp0 [4.8.0-1] (4.8.0-1+b1 Debian:13.2/stable [amd64])
Conf containerd.io (2.2.1-1~debian.13~trixie Docker CE:trixie [amd64])
`

func TestParseSimulation(t *testing.T) {
	cs, ok := ParseSimulation(simSwitch)
	if !ok || len(cs) != 10 {
		t.Fatalf("%v %+v", ok, cs)
	}
	if cs[0] != (Change{Action: "remove", Package: "docker.io", Old: "26.1.5+dfsg1-9+b9"}) {
		t.Errorf("%+v", cs[0])
	}
	if c := cs[3]; c.Action != "install" || c.Package != "containerd.io" || c.Version != "2.2.1-1~debian.13~trixie" || c.Release != "Docker CE:trixie" || c.Arch != "amd64" {
		t.Errorf("%+v", c)
	}
	if c := cs[9]; c.Action != "upgrade" || c.Old != "4.8.0-1" {
		t.Errorf("%+v", c)
	}
	if _, ok := ParseSimulation("Inst broken line\n"); ok {
		t.Error("unparsable Inst accepted")
	}
	if c, _ := ParseSimulation("Inst x [2.0] (1.0 Debian:13/stable [amd64])\n"); c[0].Action != "downgrade" {
		t.Errorf("%+v", c)
	}
	a, _ := ParseSimulation(simSwitch)
	b, _ := ParseSimulation(strings.Replace(simSwitch, "5:29.1.3-1~debian.13~trixie Docker CE:trixie [amd64])\nInst docker-buildx", "5:29.1.4-1~debian.13~trixie Docker CE:trixie [amd64])\nInst docker-buildx", 1))
	if ChangesDigest(a) == ChangesDigest(b) {
		t.Error("a changed candidate must change the digest")
	}
}

const policyOut = `docker-ce:
  Installed: (none)
  Candidate: 5:29.1.3-1~debian.13~trixie
  Version table:
     5:29.1.3-1~debian.13~trixie 500
        500 https://download.docker.com/linux/debian trixie/stable amd64 Packages
     5:29.1.2-1~debian.13~trixie 500
        500 https://download.docker.com/linux/debian trixie/stable amd64 Packages
docker.io:
  Installed: 26.1.5+dfsg1-9+b9
  Candidate: 26.1.5+dfsg1-9+b9
  Version table:
 *** 26.1.5+dfsg1-9+b9 500
        500 http://deb.debian.org/debian trixie/main amd64 Packages
        100 /var/lib/dpkg/status
docker-compose:
  Installed: (none)
  Candidate: (none)
  Version table:
`

func TestParsePolicy(t *testing.T) {
	p := ParsePolicy(policyOut)
	ce := p["docker-ce"]
	if ce.Candidate != "5:29.1.3-1~debian.13~trixie" || ce.Installed != "" || len(ce.Sources) != 1 || !ce.FromDockerRepo(trixie) || ce.OnlyOffDocker() {
		t.Fatalf("%+v", ce)
	}
	io := p["docker.io"]
	if io.Installed != "26.1.5+dfsg1-9+b9" || io.FromDockerRepo(trixie) || !io.OnlyOffDocker() || len(io.Sources) != 1 {
		t.Fatalf("%+v", io)
	}
	if c := p["docker-compose"]; c.Candidate != "" || c.OnlyOffDocker() {
		t.Fatalf("%+v", c)
	}
	if ce.FromDockerRepo(Distro{ID: "debian", Codename: "bookworm", Arch: "amd64"}) {
		t.Error("another suite must not count as Docker's repository for this release")
	}
}

func TestReadDpkgStatus(t *testing.T) {
	st := "Package: docker.io\nStatus: install ok installed\nVersion: 26.1.5\n\nPackage: runc\nStatus: deinstall ok config-files\nVersion: 1\n\nPackage: containerd\nStatus: install ok not-installed\n\nPackage: nginx\nStatus: install ok installed\nVersion: 1\n"
	got, err := ReadDpkgStatus(strings.NewReader(st), AllPackageNames())
	if err != nil || len(got) != 1 || got["docker.io"] != "26.1.5" {
		t.Fatalf("%v %v", got, err)
	}
}

func TestTargets(t *testing.T) {
	for _, ok := range []string{"docker-ce=5:29.1.3-1~debian.13~trixie", "containerd.io=2.2.1-1", "docker.io=29.7.2-0ubuntu1", "docker-compose-v2=2.40.3+ds1-0ubuntu1"} {
		if !ValidTarget(ok) {
			t.Errorf("%s refused", ok)
		}
	}
	for _, bad := range []string{"docker-ce", "runc=1.0", "nginx=1", "docker-ce=", "docker-ce=-o", "docker-ce=1 2", "docker-ce=a", "docker-ce=1/../2", "=1.0"} {
		if ValidTarget(bad) {
			t.Errorf("%s accepted", bad)
		}
	}
}

func TestCompareVersions(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"1.0", "1.0", 0}, {"1.0", "1.1", -1}, {"1:1.0", "2.0", 1}, {"1.0~rc1", "1.0", -1}, {"2.26.1-4", "2", 1},
		{"1.9.0", "1.10.0", -1}, {"5:29.1.3-1~debian.13~trixie", "5:29.1.2-1~debian.13~trixie", 1}, {"1.0-1", "1.0-1+b1", -1},
		{"1.0a", "1.0", 1}, {"1.0", "1.0+", -1},
	}
	for _, c := range cases {
		if got := CompareVersions(c.a, c.b); got != c.want {
			t.Errorf("%s vs %s = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}
