// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

// Package guard contains repository-wide static security guards.
//
// TestNoProcessExecution enforces ADR 0001/0008: no package may spawn
// processes except internal/broker/runner, which runs allow-listed binaries
// with fixed argv, no shell, as the unprivileged service user.
package guard

import (
	"crypto/sha256"
	"encoding/hex"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

var forbiddenImports = map[string]string{
	"os/exec":   "process execution",
	"plugin":    "dynamic Go plugin loading",
	"unsafe":    "memory-unsafe operations",
	"net/rpc":   "generic RPC (arbitrary method invocation)",
	"debug/elf": "binary inspection is not needed by the API",
}

var forbiddenCalls = map[string]bool{
	"syscall.Exec": true, "syscall.ForkExec": true, "syscall.StartProcess": true,
	"os.StartProcess": true, "syscall.Setuid": true, "syscall.Setgid": true,
}

// allowedExecRoots lists the only directories allowed to execute programs.
// Adding an entry requires security review (ADR 0008).
// internal/netprobe/: the M11 hc-net-probe helper runs only nft -j list ruleset and nft list ruleset.
// cmd/hc-storage-replace/: the M9-2 helper runs only replaceexec.ValidArgv commands.
// internal/composeexec/: the M12-2 hc-docker-compose helper runs only composeexec.ValidArgv commands.
var allowedExecRoots = []string{"internal/broker/runner/", "internal/storageprobe/", "cmd/hc-mergerfs-apply/", "internal/netprobe/", "cmd/hc-storage-replace/", "internal/composeexec/", "cmd/hc-storage-apply/"}

func TestNoProcessExecution(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	checked := 0
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == "testdata" || d.Name() == "node_modules") {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		allowExec := false
		for _, a := range allowedExecRoots {
			if strings.HasPrefix(rel, a) {
				allowExec = true
				break
			}
		}
		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly|parser.ParseComments)
		if err != nil {
			return err
		}
		for _, imp := range f.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			if p == "os/exec" && allowExec {
				continue // os/exec is the reviewed exemption (ADR 0008)
			}
			if why, bad := forbiddenImports[p]; bad && why != "" {
				t.Errorf("%s imports %q (%s) — forbidden by ADR 0001", rel, p, why)
			}
		}
		full, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		ast.Inspect(full, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if id, ok := sel.X.(*ast.Ident); ok && forbiddenCalls[id.Name+"."+sel.Sel.Name] {
				t.Errorf("%s: call to %s.%s is forbidden by ADR 0001", fset.Position(sel.Pos()), id.Name, sel.Sel.Name)
			}
			return true
		})
		checked++
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if checked < 10 {
		t.Fatalf("guard scanned only %d files; walk root wrong?", checked)
	}
}

// TestEveryAPIRouteIsWrapped asserts that HTTP handlers in package api are
// only registered through Server.handle (which enforces authn/authz/CSRF), with
// the two documented exceptions: the /api/ 404 catch-all and the UI handler.
func TestEveryAPIRouteIsWrapped(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "../api/server.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	direct := 0
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || (sel.Sel.Name != "HandleFunc" && sel.Sel.Name != "Handle") {
			return true
		}
		if x, ok := sel.X.(*ast.SelectorExpr); ok && x.Sel.Name == "mux" && len(call.Args) > 0 {
			if lit, ok := call.Args[0].(*ast.BasicLit); ok {
				v, _ := strconv.Unquote(lit.Value)
				if v != "/api/" && v != "/" {
					t.Errorf("%s: route %q registered directly on mux, bypassing Server.handle", fset.Position(call.Pos()), v)
				}
				direct++
			}
		}
		return true
	})
	if direct != 2 {
		t.Errorf("expected exactly 2 direct mux registrations (catch-alls), found %d", direct)
	}
}

// privileged packages that must never be linked into hc-api or hlctl.
var privilegedPkgs = []string{
	"homelab-control/backend/internal/composeexec",
	"homelab-control/backend/internal/broker/runner",
	"homelab-control/backend/internal/broker/ops",
	"homelab-control/backend/internal/broker/server",
}

// moduleImports returns the module-local and std imports of the non-test
// files in a package directory.
func moduleImports(t *testing.T, root, pkg string) []string {
	t.Helper()
	dir := filepath.Join(root, strings.TrimPrefix(pkg, "homelab-control/backend"))
	fset := token.NewFileSet()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("%s: %v", pkg, err)
	}
	seen := map[string]bool{}
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, e.Name()), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range f.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			seen[p] = true
		}
	}
	out := make([]string, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	return out
}

// TestUnprivilegedBinariesDoNotLinkPrivilegedCode walks the module-local
// import graph of hc-api and hlctl.
func TestUnprivilegedBinariesDoNotLinkPrivilegedCode(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, main := range []string{"homelab-control/backend/cmd/hc-api", "homelab-control/backend/cmd/hlctl"} {
		visited := map[string]bool{}
		queue := []string{main}
		for len(queue) > 0 {
			p := queue[0]
			queue = queue[1:]
			if visited[p] {
				continue
			}
			visited[p] = true
			for _, imp := range moduleImports(t, root, p) {
				if imp == "os/exec" {
					t.Errorf("%s (linked by %s) imports os/exec", p, main)
				}
				for _, bad := range privilegedPkgs {
					if imp == bad {
						t.Errorf("%s links privileged package %s via %s", main, bad, p)
					}
				}
				if strings.HasPrefix(imp, "homelab-control/backend/") {
					queue = append(queue, imp)
				}
			}
		}
		if len(visited) < 3 {
			t.Fatalf("import walk for %s visited only %d packages", main, len(visited))
		}
	}
}

// TestStorageProbeNoLinkPrivilegedCode asserts the inert M2-4 probe helper and
// its package never link broker privileged code. The helper is a separate,
// fail-closed unit and must stay stdlib + its own tree.
func TestStorageProbeNoLinkPrivilegedCode(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, start := range []string{
		"homelab-control/backend/cmd/hc-storage-probe",
		"homelab-control/backend/internal/storageprobe",
		"homelab-control/backend/cmd/hc-mergerfs-apply",
		"homelab-control/backend/internal/mergerfsapply",
		"homelab-control/backend/cmd/hc-apt-apply",
		"homelab-control/backend/internal/aptapply",
		"homelab-control/backend/cmd/hc-net-probe",
		"homelab-control/backend/internal/netprobe",
		"homelab-control/backend/cmd/hc-docker-probe",
		"homelab-control/backend/internal/dockerprobe",
		"homelab-control/backend/cmd/hc-storage-replace",
		"homelab-control/backend/internal/replaceexec",
		"homelab-control/backend/cmd/hc-storage-apply",
		"homelab-control/backend/internal/storageapply",
		"homelab-control/backend/cmd/hc-docker-compose",
		"homelab-control/backend/internal/composeexec",
	} {
		visited := map[string]bool{}
		queue := []string{start}
		for len(queue) > 0 {
			p := queue[0]
			queue = queue[1:]
			if visited[p] {
				continue
			}
			visited[p] = true
			for _, imp := range moduleImports(t, root, p) {
				if strings.HasPrefix(imp, "homelab-control/backend/internal/broker/") {
					t.Errorf("%s links privileged broker package %s", start, imp)
				}
				if strings.HasPrefix(imp, "homelab-control/backend/") {
					queue = append(queue, imp)
				}
			}
		}
		if len(visited) < 1 {
			t.Fatalf("import walk for %s visited no packages", start)
		}
	}
}

// rootExecFiles are the only non-test files that may reference the root-exec
// handle or root templates (ADR 0008 Amendment 2). Adding one requires review.
var rootExecFiles = map[string]bool{
	"internal/broker/runner/runner.go":          true, // defines the templates and the handle
	"internal/broker/ops/svcctl.go":             true, // the systemctl controller (Act)
	"internal/broker/ops/services_write.go":     true, // apply refuses without a handle
	"internal/broker/ops/enablement.go":         true, // M2-3 enablement controller and apply (Amendment 3)
	"internal/broker/ops/hostsettings_write.go": true, // M2-6 hostnamectl/timedatectl apply (Amendment 4)
	"internal/broker/ops/ops.go":                true, // registry lists apply's templates (W1)
	"internal/broker/ops/systemctl.go":          true, // services.systemctl apply (owner 2026-11-21)
	"internal/broker/ops/authverify.go":         true, // auth.verify calls unix_chkpwd (ADR 0018)
	"internal/broker/server/server.go":          true, // passes the handle to root-exec ops only
	"cmd/hc-broker/main.go":                     true, // creates the single handle
}

var rootExecNames = map[string]bool{
	"RootExec": true, "RootArgv": true, "rootTemplates": true, "RootSystemctlStart": true,
	"RootSystemctlStop": true, "RootSystemctlRestart": true, "RootTemplate": true,
	"RootSystemctlEnable": true, "RootSystemctlDisable": true, "RootSystemctlIsEnabled": true,
	"RootSystemctlShowInstall": true, "RootSystemctlShow": true, "RootSystemctlShowManager": true,
	"RootHostnamectlSetStatic": true, "RootHostnamectlSetPretty": true, "RootHostnamectlStatus": true,
	"RootTimedatectlSetTimezone": true, "RootTimedatectlStatus": true, "RootTimedatectlListTimezones": true,
}

func TestRootExecConfined(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	found := map[string]bool{}
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == "testdata" || d.Name() == "node_modules") {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		ast.Inspect(f, func(n ast.Node) bool {
			var name string
			switch x := n.(type) {
			case *ast.SelectorExpr:
				name = x.Sel.Name
			case *ast.Ident:
				name = x.Name
			}
			if rootExecNames[name] {
				found[rel] = true
				if !rootExecFiles[rel] {
					t.Errorf("%s references %s; root execution is confined to reviewed files (ADR 0008 Amendment 2)", fset.Position(n.Pos()), name)
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for f := range rootExecFiles {
		if !found[f] {
			t.Errorf("%s is listed as a root-exec file but no longer references it; shrink the list", f)
		}
	}
}

// ext4FormatTemplateFiles are the only non-test files that may name
// mkfs.ext4. Adding one is a review of a format caller. ADR 0019: the format
// runs in hc-storage-apply; the broker runner has no mkfs template.
var ext4FormatTemplateFiles = map[string]bool{
	"internal/storageapply/grammar.go":  true, // mkfs.ext4 -q -- <by-id>, the closed grammar
	"internal/api/xfs.go":               true, // comment: the read-only page has no mkfs.xfs
	"internal/api/f2fs.go":              true, // comment: the read-only page has no mkfs.f2fs
	"internal/storageapply/protocol.go": true, // documents the kind
	"internal/storageapply/fsdetect.go": true, // why XFS/Btrfs formats refuse an existing filesystem
	"cmd/hc-storage-apply/main.go":      true, // tooling probe
	"cmd/hc-storage-apply/run.go":       true, // trusted binary paths
	"internal/broker/ops/ext4format.go": true, // describes the op; runs nothing
	"internal/broker/ops/ops.go":        true, // op descriptions; runs nothing
}

// mkfsNameRE matches every format tool the helper may run.
var mkfsNameRE = regexp.MustCompile(`mkfs\.(ext[234]|xfs|btrfs|vfat|exfat|ntfs|f2fs)\b`)

// TestUnusedStorageRootTemplateConfined is T1 (PR #74 security review),
// updated when ext4.format became the caller and again when the format moved
// into hc-storage-apply (ADR 0019). mkfs stays out of every other non-test
// file, and the broker runner can never hold it.
func TestUnusedStorageRootTemplateConfined(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == "testdata" || d.Name() == "node_modules") {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		if ext4FormatTemplateFiles[rel] {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		s := string(b)
		if strings.Contains(s, "RootMkfsExt4") || mkfsNameRE.MatchString(s) {
			t.Errorf("%s mentions a mkfs tool; only hc-storage-apply may run one (ADR 0019)", rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for f := range ext4FormatTemplateFiles {
		b, err := os.ReadFile(filepath.Join(root, f))
		if err != nil || (!strings.Contains(string(b), "RootMkfsExt4") && !mkfsNameRE.Match(b)) {
			t.Errorf("%s is an ext4 format template file but does not name the template", f)
		}
	}
}

var sfdiskTemplateFiles = map[string]bool{
	// ADR 0019: GPT writes run in hc-storage-apply.
	"internal/storageapply/grammar.go":  true,
	"internal/storageapply/plan.go":     true,
	"internal/storageapply/protocol.go": true,
	"cmd/hc-storage-apply/main.go":      true,
	"cmd/hc-storage-apply/run.go":       true,
	"internal/broker/ops/ops.go":        true, // op descriptions; runs nothing
	"internal/broker/ops/partapply.go":  true, // describes the op; runs nothing
	// Parses `sfdisk --json` output for the read-back; it cannot execute
	// anything (only the runner can, see the exec guards above).
	"internal/partplan/readback.go": true,
	// Names sfdisk in a printed md replacement step; it runs nothing.
	"internal/replaceplan/tech.go": true,
	// Names sfdisk only to refuse the partition-table copy step.
	"internal/replaceexec/replaceexec.go": true,
}

func TestSfdiskTemplateConfined(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == "testdata" || d.Name() == "node_modules") {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		if sfdiskTemplateFiles[rel] {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Contains(string(b), "RootSfdiskGPT") || strings.Contains(string(b), "sfdisk") {
			t.Errorf("%s mentions sfdisk; only hc-storage-apply may run it (ADR 0019)", rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

const storageHelperUnit = "homelab-control-storage-helper.service"

// storageHelperUnitSHA256 pins the unused helper file. systemd uses the last
// assignment of a key; any edit (including a later PrivateDevices=no) must
// change this hash on purpose (H1).
const storageHelperUnitSHA256 = "a08bf5b9ae1653acd9101487b72f094d3fcf1ca8a6d591a9b17974e903c9d4c9"

func repoRoot(t *testing.T) string {
	t.Helper()
	backend, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(backend, "..")
}

func unitAssignments(body, key string) []string {
	var out []string
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "[") {
			continue
		}
		if strings.HasPrefix(line, key+"=") {
			out = append(out, strings.TrimPrefix(line, key+"="))
		}
	}
	return out
}

// unitSettingLast returns systemd's effective value (last assignment). It
// fails the test if a singleton key is set more than once.
func unitSettingLast(t *testing.T, body, key string) (string, bool) {
	t.Helper()
	vals := unitAssignments(body, key)
	if len(vals) == 0 {
		return "", false
	}
	if len(vals) > 1 {
		t.Errorf("unit key %s assigned %d times %q; systemd uses the last", key, len(vals), vals)
	}
	return vals[len(vals)-1], true
}

func unitHasKey(body, key string) bool {
	return len(unitAssignments(body, key)) > 0
}

// TestUnusedStorageHelperUnitConfined is G3 unused-helper packaging: the unit
// ships closed (no [Install], PrivateDevices=yes, no DeviceAllow, no caps,
// ExecStart=/bin/false) and the broker unit is unchanged. Non-test Go must
// not name the helper. This is not O-1 and not execute wiring.
func TestUnusedStorageHelperUnitConfined(t *testing.T) {
	root := repoRoot(t)
	common := filepath.Join(root, "packaging", "common")
	brokerB, err := os.ReadFile(filepath.Join(common, "homelab-control-broker.service"))
	if err != nil {
		t.Fatal(err)
	}
	helperB, err := os.ReadFile(filepath.Join(common, storageHelperUnit))
	if err != nil {
		t.Fatal(err)
	}
	apiB, err := os.ReadFile(filepath.Join(common, "homelab-control.service"))
	if err != nil {
		t.Fatal(err)
	}
	broker := string(brokerB)
	helper := string(helperB)
	api := string(apiB)

	sum := sha256.Sum256(helperB)
	gotHash := hex.EncodeToString(sum[:])
	if gotHash != storageHelperUnitSHA256 {
		t.Errorf("helper unit sha256=%s want %s; any edit must update this test (H1)", gotHash, storageHelperUnitSHA256)
	}

	nUnit, nService, nOther := 0, 0, 0
	for _, line := range strings.Split(helper, "\n") {
		switch strings.TrimSpace(line) {
		case "[Unit]":
			nUnit++
		case "[Service]":
			nService++
		case "[Install]":
			t.Error("helper must not have [Install]; it is unused")
		default:
			if strings.HasPrefix(strings.TrimSpace(line), "[") {
				nOther++
			}
		}
	}
	if nUnit != 1 || nService != 1 || nOther != 0 {
		t.Errorf("helper sections [Unit]=%d [Service]=%d other=%d; want 1/1/0", nUnit, nService, nOther)
	}

	if v, ok := unitSettingLast(t, broker, "PrivateDevices"); !ok || v != "yes" {
		t.Errorf("broker PrivateDevices=%q; keep yes (do not widen the main broker)", v)
	}
	if v, ok := unitSettingLast(t, broker, "CapabilityBoundingSet"); !ok || v != "CAP_SETUID CAP_SETGID" {
		t.Errorf("broker CapabilityBoundingSet=%q; do not add storage caps to the main broker", v)
	}
	if unitHasKey(broker, "DeviceAllow") {
		t.Error("broker must not gain DeviceAllow")
	}
	if strings.Contains(broker, storageHelperUnit) || strings.Contains(api, storageHelperUnit) {
		t.Error("api/broker units must not pull in the unused storage helper")
	}

	if v, ok := unitSettingLast(t, helper, "PrivateDevices"); !ok || v != "yes" {
		t.Errorf("helper PrivateDevices=%q; unused helper cannot see disks", v)
	}
	if unitHasKey(helper, "DeviceAllow") {
		t.Error("helper must not set DeviceAllow; that is O-1 / wiring")
	}
	if v, ok := unitSettingLast(t, helper, "CapabilityBoundingSet"); !ok || v != "" {
		t.Errorf("helper CapabilityBoundingSet=%q; keep empty", v)
	}
	if v, ok := unitSettingLast(t, helper, "ExecStart"); !ok || v != "/bin/false" {
		t.Errorf("helper ExecStart=%q; unused helper must not run a real binary", v)
	}
	if v, ok := unitSettingLast(t, helper, "RefuseManualStart"); !ok || v != "yes" {
		t.Errorf("helper RefuseManualStart=%q; keep yes", v)
	}
	if v, ok := unitSettingLast(t, helper, "ConditionPathExists"); !ok || v != "/nonexistent-unused" {
		t.Errorf("helper ConditionPathExists=%q; keep /nonexistent-unused", v)
	}
	for _, key := range []string{
		"Restart", "User", "ExecStartPre", "ExecStartPost", "ExecStop",
		"DeviceAllow", "WantedBy", "RequiredBy", "Also", "Alias",
		"Wants", "Requires", "BindPaths", "BindReadOnlyPaths",
	} {
		if unitHasKey(helper, key) {
			t.Errorf("helper must not set %s", key)
		}
	}

	backend := filepath.Join(root, "backend")
	err = filepath.WalkDir(backend, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == "testdata" || d.Name() == "node_modules") {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Contains(string(b), storageHelperUnit) {
			rel, _ := filepath.Rel(backend, path)
			t.Errorf("%s names unused storage helper unit; keep it packaging-only until a wiring PR", rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	for _, rel := range []string{
		"packaging/debian/build-deb.sh",
		"packaging/fedora/build-rpm.sh",
		"packaging/arch/build-pkg.sh",
	} {
		b, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), storageHelperUnit) {
			t.Errorf("%s does not ship %s", rel, storageHelperUnit)
		}
		needles := []string{
			"enable --now", "systemctl enable", "preset",
			"WantedBy", "Also=", "Alias=",
			"systemctl stop", "disable --now",
		}
		for _, line := range strings.Split(string(b), "\n") {
			if !strings.Contains(line, storageHelperUnit) {
				continue
			}
			for _, n := range needles {
				if strings.Contains(line, n) {
					t.Errorf("%s must not %s the unused helper: %s", rel, n, strings.TrimSpace(line))
				}
			}
		}
	}
}

// TestAptApplyHelperConfined keeps hc-apt-apply a file writer only: it may
// not execute programs or open network connections, and its unit has no
// capability, no network and writes only /etc/apt plus its state directory.
func TestAptApplyHelperConfined(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"homelab-control/backend/cmd/hc-apt-apply", "homelab-control/backend/internal/aptapply", "homelab-control/backend/internal/safefile"} {
		for _, imp := range moduleImports(t, root, p) {
			switch imp {
			case "os/exec", "net", "net/http", "syscall/js", "plugin":
				t.Errorf("%s imports %s", p, imp)
			}
		}
	}
	unit, err := os.ReadFile(filepath.Join(root, "..", "packaging/common/homelab-control-apt-apply@.service"))
	if err != nil {
		t.Fatal(err)
	}
	lines := map[string]bool{}
	for _, l := range strings.Split(string(unit), "\n") {
		lines[strings.TrimSpace(l)] = true
	}
	for _, want := range []string{"CapabilityBoundingSet=", "AmbientCapabilities=", "NoNewPrivileges=yes", "ProtectSystem=strict",
		"ReadWritePaths=/etc/apt", "PrivateNetwork=yes", "IPAddressDeny=any", "RestrictAddressFamilies=AF_UNIX",
		"ConditionPathExists=/etc/homelab-control/apt-apply.enabled", "RefuseManualStart=yes"} {
		if !lines[want] {
			t.Errorf("hc-apt-apply unit lacks %q", want)
		}
	}
	for l := range lines {
		if strings.HasPrefix(l, "ReadWritePaths=") && l != "ReadWritePaths=/etc/apt" {
			t.Errorf("unexpected writable path: %s", l)
		}
	}
}

// TestNetProbeHelperConfined keeps hc-net-probe a reader of the live firewall
// ruleset: no network client code, and a unit with CAP_NET_ADMIN only, no IP
// traffic, netlink and the activation socket only, and no writable path.
func TestNetProbeHelperConfined(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"homelab-control/backend/cmd/hc-net-probe", "homelab-control/backend/internal/netprobe"} {
		for _, imp := range moduleImports(t, root, p) {
			switch imp {
			case "net", "net/http", "syscall/js", "plugin":
				t.Errorf("%s imports %s", p, imp)
			}
		}
	}
	unit, err := os.ReadFile(filepath.Join(root, "..", "packaging/common/homelab-control-net-probe@.service"))
	if err != nil {
		t.Fatal(err)
	}
	lines := map[string]bool{}
	for _, l := range strings.Split(string(unit), "\n") {
		lines[strings.TrimSpace(l)] = true
	}
	for _, want := range []string{"CapabilityBoundingSet=CAP_NET_ADMIN", "AmbientCapabilities=CAP_NET_ADMIN", "NoNewPrivileges=yes",
		"ProtectSystem=strict", "PrivateDevices=yes", "IPAddressDeny=any", "RestrictAddressFamilies=AF_NETLINK AF_UNIX",
		"ConditionPathExists=/etc/homelab-control/net-probe.enabled", "RefuseManualStart=yes"} {
		if !lines[want] {
			t.Errorf("hc-net-probe unit lacks %q", want)
		}
	}
	for l := range lines {
		if strings.HasPrefix(l, "ReadWritePaths=") || strings.HasPrefix(l, "PrivateNetwork=") || strings.HasPrefix(l, "DeviceAllow=") || strings.HasPrefix(l, "[Install]") {
			t.Errorf("hc-net-probe unit must not set %s", l)
		}
	}
}

// TestDockerProbeHelperConfined keeps hc-docker-probe (M12-1) the only Docker
// socket client and a reader: no exec, its unit holds CAP_DAC_OVERRIDE only,
// Unix sockets only in a private network namespace, nothing writable, opt-in
// and socket-activated only. hc-api, hlctl and the broker never link it, and
// the shared model package opens no socket.
func TestDockerProbeHelperConfined(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"homelab-control/backend/cmd/hc-docker-probe", "homelab-control/backend/internal/dockerprobe"} {
		for _, imp := range moduleImports(t, root, p) {
			switch imp {
			case "os/exec", "syscall/js", "plugin", "net/rpc", "crypto/tls":
				t.Errorf("%s imports %s", p, imp)
			}
		}
	}
	for _, imp := range moduleImports(t, root, "homelab-control/backend/internal/dockerinfo") {
		if imp == "net" || imp == "net/http" || imp == "os/exec" || strings.HasPrefix(imp, "homelab-control/") {
			t.Errorf("dockerinfo must stay a pure model package; it imports %s", imp)
		}
	}
	for _, start := range []string{"homelab-control/backend/cmd/hc-api", "homelab-control/backend/cmd/hlctl", "homelab-control/backend/cmd/hc-broker"} {
		visited := map[string]bool{}
		queue := []string{start}
		for len(queue) > 0 {
			p := queue[0]
			queue = queue[1:]
			if visited[p] {
				continue
			}
			visited[p] = true
			if p == "homelab-control/backend/internal/dockerprobe" {
				t.Errorf("%s links the Docker socket client internal/dockerprobe", start)
			}
			for _, imp := range moduleImports(t, root, p) {
				if strings.HasPrefix(imp, "homelab-control/backend/") {
					queue = append(queue, imp)
				}
			}
		}
	}
	src, err := os.ReadFile(filepath.Join(root, "internal/dockerprobe/dockerprobe.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, banned := range []string{"http.MethodPost", "http.MethodDelete", "http.MethodPut", `"POST"`, `"DELETE"`, `"PUT"`, `DialContext(ctx, "tcp"`} {
		if strings.Contains(string(src), banned) {
			t.Errorf("dockerprobe contains %s: the helper sends GET requests over Unix sockets only", banned)
		}
	}
	unit, err := os.ReadFile(filepath.Join(root, "..", "packaging/common/homelab-control-docker-probe@.service"))
	if err != nil {
		t.Fatal(err)
	}
	lines := map[string]bool{}
	for _, l := range strings.Split(string(unit), "\n") {
		lines[strings.TrimSpace(l)] = true
	}
	for _, want := range []string{"CapabilityBoundingSet=CAP_DAC_OVERRIDE", "AmbientCapabilities=CAP_DAC_OVERRIDE", "NoNewPrivileges=yes",
		"ProtectSystem=strict", "ProtectHome=read-only", "PrivateDevices=yes", "PrivateNetwork=yes", "IPAddressDeny=any", "RestrictAddressFamilies=AF_UNIX",
		"ConditionPathExists=/etc/homelab-control/docker-probe.enabled", "RefuseManualStart=yes"} {
		if !lines[want] {
			t.Errorf("hc-docker-probe unit lacks %q", want)
		}
	}
	for l := range lines {
		if strings.HasPrefix(l, "ReadWritePaths=") || strings.HasPrefix(l, "DeviceAllow=") || strings.HasPrefix(l, "SupplementaryGroups=") || strings.HasPrefix(l, "[Install]") {
			t.Errorf("hc-docker-probe unit must not set %s", l)
		}
	}
}

// TestStorageReplaceHelperConfined pins the M9-2 helper unit: read-write only
// on the reviewed block-device classes and /dev/zfs (never mknod, never a
// character device), CAP_SYS_ADMIN and CAP_SYS_RAWIO only, no network, opt-in,
// socket-activated only. The helper imports no network client.
func TestStorageReplaceHelperConfined(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"homelab-control/backend/cmd/hc-storage-replace", "homelab-control/backend/internal/replaceexec"} {
		for _, imp := range moduleImports(t, root, p) {
			switch imp {
			case "net", "net/http", "syscall/js", "plugin":
				t.Errorf("%s imports %s", p, imp)
			}
		}
	}
	unit, err := os.ReadFile(filepath.Join(root, "..", "packaging/common/homelab-control-storage-replace@.service"))
	if err != nil {
		t.Fatal(err)
	}
	lines := map[string]bool{}
	for _, l := range strings.Split(string(unit), "\n") {
		lines[strings.TrimSpace(l)] = true
	}
	for _, want := range []string{"CapabilityBoundingSet=CAP_SYS_ADMIN CAP_SYS_RAWIO", "NoNewPrivileges=yes", "DevicePolicy=closed",
		"PrivateNetwork=yes", "IPAddressDeny=any", "ProtectSystem=full",
		"ConditionPathExists=/etc/homelab-control/storage-replace.enabled", "RefuseManualStart=yes",
		// btrfs replace start (without -B) daemonizes a child that does the
		// copy inside its ioctl; killing it cancels the replace (VM finding
		// 2026-12-01: "canceled ... at 0.0%"). Only the main process is stopped.
		"KillMode=process"} {
		if !lines[want] {
			t.Errorf("hc-storage-replace unit lacks %q", want)
		}
	}
	allowed := map[string]bool{"DeviceAllow=block-sd rw": true, "DeviceAllow=block-blkext rw": true, "DeviceAllow=block-virtblk rw": true,
		"DeviceAllow=block-md rw": true, "DeviceAllow=block-device-mapper r": true, "DeviceAllow=/dev/zfs rw": true}
	for l := range lines {
		if strings.HasPrefix(l, "DeviceAllow=") && !allowed[l] {
			t.Errorf("unreviewed device rule: %s", l)
		}
		if strings.HasPrefix(l, "[Install]") || strings.HasPrefix(l, "PrivateDevices=yes") {
			t.Errorf("hc-storage-replace unit must not set %s", l)
		}
	}
}

// TestStorageApplyHelperConfined pins hc-storage-apply (ADR 0019): one exec
// site, which checks the closed grammar itself; no network client; never
// linked by hc-api or hlctl; a unit that is opt-in, socket-activated only, has
// read-write access to whole disks and partitions only (never md, zvol,
// device-mapper or a character device), CAP_SYS_ADMIN only and no network.
func TestStorageApplyHelperConfined(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"homelab-control/backend/cmd/hc-storage-apply", "homelab-control/backend/internal/storageapply"} {
		for _, imp := range moduleImports(t, root, p) {
			switch imp {
			case "net", "net/http", "syscall/js", "plugin", "net/rpc", "crypto/tls":
				t.Errorf("%s imports %s", p, imp)
			}
			if p == "homelab-control/backend/internal/storageapply" && imp == "os/exec" {
				t.Errorf("internal/storageapply imports os/exec; only cmd/hc-storage-apply/run.go may execute")
			}
		}
	}
	for _, start := range []string{"homelab-control/backend/cmd/hc-api", "homelab-control/backend/cmd/hlctl"} {
		visited := map[string]bool{}
		queue := []string{start}
		for len(queue) > 0 {
			p := queue[0]
			queue = queue[1:]
			if visited[p] {
				continue
			}
			visited[p] = true
			if p == "homelab-control/backend/internal/storageapply" || p == "homelab-control/backend/cmd/hc-storage-apply" {
				t.Errorf("%s links %s", start, p)
			}
			for _, imp := range moduleImports(t, root, p) {
				if strings.HasPrefix(imp, "homelab-control/backend/") {
					queue = append(queue, imp)
				}
			}
		}
	}
	ents, err := os.ReadDir(filepath.Join(root, "cmd/hc-storage-apply"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		src, err := os.ReadFile(filepath.Join(root, "cmd/hc-storage-apply", e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		n := strings.Count(string(src), "exec.Command")
		if e.Name() != "run.go" && (n > 0 || strings.Contains(string(src), "\"os/exec\"")) {
			t.Errorf("%s executes; only run.go may", e.Name())
		}
		if e.Name() == "run.go" && (n != 1 || !strings.Contains(string(src), "if !storageapply.ValidArgv(argv)")) {
			t.Errorf("run.go must have exactly one exec.Command, guarded by storageapply.ValidArgv")
		}
	}
	unit, err := os.ReadFile(filepath.Join(root, "..", "packaging/common/homelab-control-storage-apply@.service"))
	if err != nil {
		t.Fatal(err)
	}
	lines := map[string]bool{}
	for _, l := range strings.Split(string(unit), "\n") {
		lines[strings.TrimSpace(l)] = true
	}
	// CAP_SYS_PTRACE and CAP_DAC_READ_SEARCH only read other processes' fd links
	// (ADR 0019, C-3-1 pin); ~@debug must keep the ptrace system calls denied.
	for _, want := range []string{"CapabilityBoundingSet=CAP_SYS_ADMIN CAP_SYS_PTRACE CAP_DAC_READ_SEARCH",
		"AmbientCapabilities=CAP_SYS_ADMIN CAP_SYS_PTRACE CAP_DAC_READ_SEARCH",
		"SystemCallFilter=~@mount @swap @reboot @module @obsolete @debug @cpu-emulation @clock", "NoNewPrivileges=yes", "DevicePolicy=closed",
		"PrivateNetwork=yes", "IPAddressDeny=any", "ProtectSystem=strict", "RuntimeDirectoryPreserve=yes",
		"ConditionPathExists=/etc/homelab-control/storage-apply.enabled", "RefuseManualStart=yes",
		// The mount kinds write /etc/fstab and make mount points (Codex review of #240, finding 9).
		"ReadWritePaths=/etc /mnt /srv",
		// Every rule LVM needs must be present, not only allowed (Codex review
		// of #241 round 2, finding 7): without them the helper fails after
		// writing PV or VG metadata.
		"DeviceAllow=block-sd rw", "DeviceAllow=block-blkext rw", "DeviceAllow=block-virtblk rw",
		"DeviceAllow=block-device-mapper rw", "DeviceAllow=/dev/mapper/control rw",
		"ReadWritePaths=-/run/lvm -/run/lock/lvm -/run/dmeventd-server -/run/dmeventd-client",
		"ExecStartPre=-+/usr/sbin/modprobe -q -a dm-raid dm-cache dm-cache-smq",
		"ExecStart=/usr/lib/homelab-control/hc-storage-apply", "LimitMEMLOCK=128M"} {
		if !lines[want] {
			t.Errorf("hc-storage-apply unit lacks %q", want)
		}
	}
	// LVM (lvm.raid.create) creates device-mapper devices: dm block devices and
	// /dev/mapper/control, nothing else.
	allowed := map[string]bool{"DeviceAllow=block-sd rw": true, "DeviceAllow=block-blkext rw": true, "DeviceAllow=block-virtblk rw": true,
		"DeviceAllow=block-device-mapper rw": true, "DeviceAllow=/dev/mapper/control rw": true}
	writable := map[string]bool{"ReadWritePaths=/etc /mnt /srv": true,
		"ReadWritePaths=-/run/lvm -/run/lock/lvm -/run/dmeventd-server -/run/dmeventd-client": true}
	for l := range lines {
		if strings.HasPrefix(l, "DeviceAllow=") && !allowed[l] {
			t.Errorf("unreviewed device rule: %s", l)
		}
		// Mounts write /etc/fstab and mount points; LVM its run-time state.
		if strings.HasPrefix(l, "ReadWritePaths=") && !writable[l] {
			t.Errorf("unreviewed writable path: %s", l)
		}
		if strings.HasPrefix(l, "[Install]") || strings.HasPrefix(l, "PrivateDevices=yes") {
			t.Errorf("hc-storage-apply unit must not set %s", l)
		}
		// The only command that runs outside the sandbox ("+") loads the three
		// in-tree modules LVM RAID and cache need; nothing else may run there.
		if strings.HasPrefix(l, "ExecStart") && l != "ExecStart=/usr/lib/homelab-control/hc-storage-apply" &&
			l != "ExecStartPre=-+/usr/sbin/modprobe -q -a dm-raid dm-cache dm-cache-smq" {
			t.Errorf("unreviewed command in the hc-storage-apply unit: %s", l)
		}
	}
	sock, err := os.ReadFile(filepath.Join(root, "..", "packaging/common/homelab-control-storage-apply.socket"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"SocketMode=0600", "SocketUser=root", "Accept=yes", "ListenStream=/run/homelab-control/storage-apply.sock"} {
		if !strings.Contains(string(sock), want) {
			t.Errorf("hc-storage-apply socket lacks %q", want)
		}
	}
}

// TestDockerComposeHelperConfined pins the M12-2 hc-docker-compose helper
// (ADR 0008 Amendment 23): it is the only unit that runs docker compose; it
// runs only composeexec.ValidArgv argv through one exec site; its unit holds
// the reviewed capabilities only, Unix sockets only in a private network
// namespace, opt-in and socket-activated only. hc-api, hlctl and the broker
// never link it, and the shared model composeinfo stays free of I/O.
func TestDockerComposeHelperConfined(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"homelab-control/backend/cmd/hc-docker-compose", "homelab-control/backend/internal/composeexec"} {
		for _, imp := range moduleImports(t, root, p) {
			switch imp {
			case "net", "net/http", "syscall/js", "plugin", "net/rpc", "crypto/tls":
				t.Errorf("%s imports %s", p, imp)
			}
		}
	}
	for _, imp := range moduleImports(t, root, "homelab-control/backend/internal/composeinfo") {
		if imp == "os" || imp == "net" || imp == "net/http" || imp == "os/exec" || imp == "syscall" || strings.HasPrefix(imp, "homelab-control/") {
			t.Errorf("composeinfo must stay a pure model package; it imports %s", imp)
		}
	}
	for _, start := range []string{"homelab-control/backend/cmd/hc-api", "homelab-control/backend/cmd/hlctl", "homelab-control/backend/cmd/hc-broker"} {
		visited := map[string]bool{}
		queue := []string{start}
		for len(queue) > 0 {
			p := queue[0]
			queue = queue[1:]
			if visited[p] {
				continue
			}
			visited[p] = true
			if p == "homelab-control/backend/internal/composeexec" {
				t.Errorf("%s links the Compose helper internal/composeexec", start)
			}
			for _, imp := range moduleImports(t, root, p) {
				if strings.HasPrefix(imp, "homelab-control/backend/") {
					queue = append(queue, imp)
				}
			}
		}
	}
	// One exec site, and it checks the grammar itself.
	ents, err := os.ReadDir(filepath.Join(root, "internal/composeexec"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		src, err := os.ReadFile(filepath.Join(root, "internal/composeexec", e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		n := strings.Count(string(src), "exec.Command")
		if e.Name() != "run.go" && n > 0 {
			t.Errorf("%s calls exec.Command; only run.go may", e.Name())
		}
		if e.Name() == "run.go" && (n != 1 || !strings.Contains(string(src), "if !ValidArgv(c.Argv)")) {
			t.Errorf("run.go must have exactly one exec.Command, guarded by ValidArgv")
		}
	}
	unit, err := os.ReadFile(filepath.Join(root, "..", "packaging/common/homelab-control-docker-compose@.service"))
	if err != nil {
		t.Fatal(err)
	}
	lines := map[string]bool{}
	for _, l := range strings.Split(string(unit), "\n") {
		lines[strings.TrimSpace(l)] = true
	}
	for _, want := range []string{"CapabilityBoundingSet=CAP_DAC_OVERRIDE CAP_DAC_READ_SEARCH CAP_CHOWN CAP_FOWNER CAP_SETUID CAP_SETGID CAP_KILL",
		"NoNewPrivileges=yes", "PrivateNetwork=yes", "IPAddressDeny=any", "RestrictAddressFamilies=AF_UNIX", "ProtectSystem=full", "PrivateDevices=yes",
		"StateDirectory=homelab-control-docker", "ConditionPathExists=/etc/homelab-control/docker-compose.enabled", "RefuseManualStart=yes"} {
		if !lines[want] {
			t.Errorf("hc-docker-compose unit lacks %q", want)
		}
	}
	for l := range lines {
		if strings.HasPrefix(l, "DeviceAllow=") || strings.HasPrefix(l, "SupplementaryGroups=") || strings.HasPrefix(l, "AmbientCapabilities=CAP_SYS") || strings.HasPrefix(l, "[Install]") {
			t.Errorf("hc-docker-compose unit must not set %s", l)
		}
	}
}

// TestFilesPermsHelperConfined pins the M12-2 ownership helper (ADR 0008
// Amendment 24, Proposed): only file-ownership capabilities, no network, no
// device access, opt-in and socket-activated only, and the walk engine is
// linked by hc-files-perms alone, never by hc-api, hlctl or the broker.
func TestFilesPermsHelperConfined(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"homelab-control/backend/cmd/hc-files-perms", "homelab-control/backend/internal/filesperms", "homelab-control/backend/internal/filesperms/walk"} {
		for _, imp := range moduleImports(t, root, p) {
			switch imp {
			case "os/exec", "net", "net/http", "crypto/tls", "plugin", "net/rpc", "syscall/js":
				t.Errorf("%s imports %s", p, imp)
			}
		}
	}
	for _, start := range []string{"homelab-control/backend/cmd/hc-api", "homelab-control/backend/cmd/hlctl", "homelab-control/backend/cmd/hc-broker"} {
		visited := map[string]bool{}
		queue := []string{start}
		for len(queue) > 0 {
			p := queue[0]
			queue = queue[1:]
			if visited[p] {
				continue
			}
			visited[p] = true
			if p == "homelab-control/backend/internal/filesperms/walk" {
				t.Errorf("%s links the ownership walk engine internal/filesperms/walk", start)
			}
			for _, imp := range moduleImports(t, root, p) {
				if strings.HasPrefix(imp, "homelab-control/backend/") {
					queue = append(queue, imp)
				}
			}
		}
	}
	unit, err := os.ReadFile(filepath.Join(root, "..", "packaging/common/homelab-control-files-perms@.service"))
	if err != nil {
		t.Fatal(err)
	}
	lines := map[string]bool{}
	for _, l := range strings.Split(string(unit), "\n") {
		lines[strings.TrimSpace(l)] = true
	}
	for _, want := range []string{
		"CapabilityBoundingSet=CAP_CHOWN CAP_FOWNER CAP_FSETID CAP_DAC_OVERRIDE CAP_DAC_READ_SEARCH",
		"AmbientCapabilities=CAP_CHOWN CAP_FOWNER CAP_FSETID CAP_DAC_OVERRIDE CAP_DAC_READ_SEARCH",
		"NoNewPrivileges=yes", "ProtectSystem=full", "ProtectHome=yes", "PrivateDevices=yes", "PrivateNetwork=yes", "IPAddressDeny=any",
		"RestrictAddressFamilies=AF_UNIX", "ConditionPathExists=/etc/homelab-control/files-perms.enabled", "RefuseManualStart=yes",
	} {
		if !lines[want] {
			t.Errorf("hc-files-perms unit lacks %q", want)
		}
	}
	for l := range lines {
		if strings.HasPrefix(l, "DeviceAllow=") || strings.HasPrefix(l, "SupplementaryGroups=") || strings.HasPrefix(l, "[Install]") || strings.HasPrefix(l, "ReadWritePaths=") {
			t.Errorf("hc-files-perms unit must not set %s", l)
		}
	}
}

// TestNoBinaryLinksAuthTest: internal/auth/authtest holds plain-text test
// passwords and an in-memory account store; no shipped binary may link it
// (fifth review 8).
func TestNoBinaryLinksAuthTest(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	const bad = "homelab-control/backend/internal/auth/authtest"
	mains, err := filepath.Glob(filepath.Join(root, "cmd/*"))
	if err != nil || len(mains) == 0 {
		t.Fatalf("no binaries found: %v", err)
	}
	for _, dir := range mains {
		main := "homelab-control/backend/cmd/" + filepath.Base(dir)
		visited := map[string]bool{}
		queue := []string{main}
		for len(queue) > 0 {
			p := queue[0]
			queue = queue[1:]
			if visited[p] {
				continue
			}
			visited[p] = true
			for _, imp := range moduleImports(t, root, p) {
				if imp == bad {
					t.Errorf("%s links %s via %s", main, bad, p)
				}
				if strings.HasPrefix(imp, "homelab-control/backend/") {
					queue = append(queue, imp)
				}
			}
		}
	}
}
