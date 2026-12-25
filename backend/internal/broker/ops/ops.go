// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

// Package ops is the closed registry of broker operations (ADR 0008).
//
// Rules for every operation (review checklist):
//   - read-only unless registered as a write op (Write != nil; ADR 0011) with
//     plan/apply, a risk class, a lock domain and reviewed root templates;
//   - no caller-supplied paths, commands or patterns;
//   - typed, strictly decoded args (M1 ops take none);
//   - fixed file paths opened with O_NOFOLLOW and size caps, or a fixed argv
//     through internal/broker/runner (children run unprivileged);
//   - results contain only allow-listed, non-secret fields.
package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	. "homelab-control/backend/internal/broker/types"
	"homelab-control/backend/internal/composeinfo"
	"homelab-control/backend/internal/dockerinfo"
	"homelab-control/backend/internal/filesperms"
	"homelab-control/backend/internal/mergerfsapply"
	"homelab-control/backend/internal/netinfo"
	"homelab-control/backend/internal/replaceexec"
	"homelab-control/backend/internal/storageapply"
	"homelab-control/backend/internal/storagetools"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"homelab-control/backend/internal/aptapply"
	"homelab-control/backend/internal/broker/proto"
	"homelab-control/backend/internal/broker/runner"
	"homelab-control/backend/internal/broker/writes"
	"homelab-control/backend/internal/modules"
)

// Roots lets tests point file-reading ops at a fixture tree. Root is "/" in
// production; every op path is an absolute host path joined under it.
type Roots struct {
	Root string
}

// Path maps an absolute host path into the configured root.
func (r Roots) Path(abs string) string {
	if r.Root == "" {
		return abs
	}
	return filepath.Join(r.Root, abs)
}

// Env is passed to every handler.
type Env struct {
	Runner  *runner.Runner
	Roots   Roots
	Version string
	// JournalGID is the gid of the journal reader group (systemd-journal),
	// added to journalctl children; 0 when the group does not exist.
	JournalGID uint32
	// Writes is the plan/apply framework (tokens, locks, journal); nil when
	// the operation journal could not be opened (write ops then refuse).
	Writes *writes.Framework
	// UnitFiles keeps the unit-file list between services.systemd.list calls;
	// nil reads it every time.
	UnitFiles *UnitFileCache
	// Units overrides the systemd controller (tests); nil = systemctl.
	Units UnitController
	// Enablement overrides the unit-file controller (tests); nil = systemctl.
	Enablement EnablementController
	// EtcDir is where auth.verify reads passwd and group ("" = /etc; tests).
	EtcDir string
	// Chkpwd overrides the unix_chkpwd root templates in tests (password is
	// nil for the expiry check). Production leaves it nil.
	Chkpwd func(ctx context.Context, t runner.RootTemplate, password []byte, user string) (exitCode int, err error)
	// RootExec is the root-exec handle. The server sets it in the per-call copy of
	// Env ONLY for ops whose Privilege is PrivRootExec; it is nil otherwise.
	RootExec *runner.Root
	// Systemctl overrides root systemctl execution in tests. Production leaves
	// it nil and services.systemctl uses RootExec.
	Systemctl systemctlExec
	// SnapraidStatus overrides `snapraid status` in tests. Production leaves
	// it nil. The production path runs Runner with argv exactly "status".
	SnapraidStatus func(ctx context.Context) (stdout []byte, exitCode int, err error)
	// PortsSystemctl overrides the two unprivileged systemctl reads of
	// network.ports.list (list-sockets, then show Id,Listen) in tests; it
	// receives the argv. Production leaves it nil and runs the runner.
	PortsSystemctl func(ctx context.Context, args []string) (stdout []byte, exitCode int, err error)
	// NetProbe overrides the hc-net-probe socket helper in tests. Production
	// dials net-probe.sock. The broker never runs nft itself.
	NetProbe func(ctx context.Context) (netinfo.NetProbeResult, error)
	// DockerProbe overrides the hc-docker-probe socket helper in tests.
	// Production dials docker-probe.sock. The broker never opens a Docker
	// socket itself.
	DockerProbe func(ctx context.Context, req dockerinfo.ProbeRequest) (dockerinfo.ProbeResult, error)
	// FilesPerms overrides the hc-files-perms socket helper in tests.
	// Production dials files-perms.sock. The broker never changes file
	// ownership itself (it holds no CAP_CHOWN).
	FilesPerms func(ctx context.Context, req filesperms.Request) (filesperms.Result, error)
	// FirewallShow overrides the firewall unit-state query in tests.
	// Production leaves it nil and runs the fixed firewallShowArgs argv.
	FirewallShow func(ctx context.Context) (stdout []byte, exitCode int, err error)
	// MergerFSApply overrides the socket helper in tests. Production dials
	// mergerfs-apply.sock. The broker never executes mergerfs or snapraid sync.
	MergerFSApply func(ctx context.Context, req mergerfsapply.Request) (mergerfsapply.Result, error)
	// ReplaceHelper overrides the hc-storage-replace socket helper in tests.
	// Production dials storage-replace.sock. The broker never runs zpool,
	// mdadm or btrfs itself.
	ReplaceHelper func(ctx context.Context, req replaceexec.Request) (replaceexec.Result, error)
	// ComposeHelper overrides the hc-docker-compose socket helper in tests.
	// Production dials docker-compose.sock. The broker never runs docker or
	// docker compose and never writes a project file itself.
	ComposeHelper func(ctx context.Context, req composeinfo.Request) (composeinfo.Result, error)
	// AptApply overrides the hc-apt-apply socket helper in tests. Production
	// dials apt-apply.sock. The broker never writes APT files itself.
	AptApply func(ctx context.Context, req aptapply.Request) (aptapply.Result, error)
	// AptConfigDump overrides `apt-config dump` in tests (stdout).
	AptConfigDump func(ctx context.Context) (string, error)
	// Actor is the caller as asserted by hc-api (per-call copy).
	Actor proto.Actor
	// Modules is the administrator's module setting (zero value: all enabled).
	Modules modules.Set
	// HostSettings overrides the hostnamectl/timedatectl controller (tests);
	// nil = hostnamectl and timedatectl.
	HostSettings HostSettingsController
	// StorageApply overrides the hc-storage-apply socket helper in tests.
	StorageApply func(ctx context.Context, req storageapply.Request) (storageapply.Result, error)
}

// WriteSpec documents a write op for review and the registry snapshot test
// (M2-SECURITY-ACCEPTANCE W1).
type WriteSpec struct {
	Phase      string   // "plan" or "apply"
	Risks      []string // risk classes the op can return
	LockDomain string   // lock key pattern
	Templates  []runner.RootTemplate
}

// Op is one registered operation.
type Op struct {
	Name        string
	Scope       string // required scope; "" = any authenticated actor
	Privilege   Privilege
	Timeout     time.Duration
	Description string
	Handle      func(ctx context.Context, env *Env, args json.RawMessage) (any, error)
	// AuditArgs, for ops that take arguments, summarises validated arguments
	// for the broker audit record ("" if they do not validate). Never secrets.
	AuditArgs func(args json.RawMessage) string
	// AuditResult, when set, summarises a successful result for the broker
	// audit record (for auth.verify: accepted or the refusal class). Never
	// secrets.
	AuditResult func(res any) string
	// Write is set for write ops only.
	Write *WriteSpec
	// RootTemplates declares the root templates of a root-exec op that is
	// not a write (auth.verify); write ops declare them in Write.Templates.
	RootTemplates []runner.RootTemplate
	// Admission selects the broker's admission-control bucket. Every op has a
	// known non-empty class (see the constants below); the registry test pins
	// the exact set and the server refuses an unclassified op.
	Admission AdmissionClass
}

// AdmissionClass is the broker admission bucket for an operation. Each class
// has a fixed nonblocking capacity; the global in-flight cap is the backstop.
type AdmissionClass string

const (
	// AdmissionControlPlan covers service/host-settings plans (read-only, mint
	// a token). Separate from applies so plans cannot occupy every apply slot.
	AdmissionControlPlan AdmissionClass = "control-plan"
	// AdmissionControlApply covers service/host-settings applies (root-exec).
	AdmissionControlApply AdmissionClass = "control-apply"
	// AdmissionServicesRead covers the long read-only service views.
	AdmissionServicesRead AdmissionClass = "services-read"
	// AdmissionSystemRead covers short root-read system metadata views.
	AdmissionSystemRead AdmissionClass = "system-read"
	// AdmissionPackages covers the package queries.
	AdmissionPackages AdmissionClass = "packages"
	// AdmissionProbe covers the storage probe (dedicated so package queries
	// cannot occupy it).
	AdmissionProbe AdmissionClass = "probe"
	// AdmissionInfo covers broker.info (a tiny dedicated slot so it stays
	// available under read-class saturation).
	AdmissionInfo AdmissionClass = "info"
	// AdmissionAuth covers auth.verify (login and sudo-password step-up), so
	// sign-in never waits behind reads or applies.
	AdmissionAuth AdmissionClass = "auth"
)

// Registry returns the compiled-in operation table.
func Registry() map[string]Op {
	ops := []Op{
		// ADR 0018: system-account password check for login and step-up. No
		// scope: it runs before there is a session. Root-exec for unix_chkpwd.
		{Name: "auth.verify", Scope: "", Privilege: PrivRootExec, Timeout: 10 * time.Second, Admission: AdmissionAuth,
			Description: "Check a system administrator account's password with unix_chkpwd (login and sudo-password step-up)",
			Handle:      authVerify, AuditArgs: authVerifyAuditArgs, AuditResult: authVerifyAuditResult,
			RootTemplates: []runner.RootTemplate{runner.RootUnixChkpwdVerify, runner.RootUnixChkpwdExpiry}},
		{Name: "broker.info", Scope: "", Privilege: PrivNone, Timeout: time.Second, Admission: AdmissionInfo,
			Description: "Broker version and the list of registered operations", Handle: brokerInfo},
		{Name: "hardware.dmi.identity", Scope: "hardware.read", Privilege: PrivRootRead, Timeout: 2 * time.Second, Admission: AdmissionSystemRead,
			Description: "Root-only SMBIOS identifiers (system/board/chassis serials, product UUID)", Handle: dmiIdentity},
		{Name: "services.systemd.list", Scope: "services.read", Privilege: PrivUnprivilegedExec, Timeout: 10 * time.Second, Admission: AdmissionServicesRead,
			Description: "systemd units with load/active/sub state and unit-file enablement", Handle: systemdList},
		{Name: "services.unit.logs", Scope: "services.logs", Privilege: PrivUnprivilegedExec, Timeout: 15 * time.Second, Admission: AdmissionServicesRead,
			Description: "Recent journal entries of one listed unit (args: unit, lines 1-500)", Handle: unitLogs,
			AuditArgs: logsAuditArgs},
		// M2-2 (ADR 0011; D-2…D-5). Plan is read-only (unprivileged systemctl
		// show) and mints the token; apply is the only root-exec op.
		{Name: "services.unit.plan", Scope: "services.operate", Privilege: PrivUnprivilegedExec, Timeout: 10 * time.Second, Admission: AdmissionControlPlan,
			Description: "Review start/stop/restart of one .service unit: policy check, observed state, risk class and a single-use plan token (args: unit, action)",
			Handle:      unitPlan, AuditArgs: writeAuditArgs,
			Write: &WriteSpec{Phase: "plan", Risks: []string{RiskReversible, RiskDisruptive}, LockDomain: "service:<unit id>"}},
		{Name: "services.unit.apply", Scope: "services.operate", Privilege: PrivRootExec, Timeout: 55 * time.Second, Admission: AdmissionControlApply,
			Description: "Execute a reviewed start/stop/restart with its plan token; journaled, verified by reading the state back (args: unit, action, token)",
			Handle:      unitApply, AuditArgs: writeAuditArgs,
			Write: &WriteSpec{Phase: "apply", Risks: []string{RiskReversible, RiskDisruptive}, LockDomain: "service:<unit id>",
				Templates: []runner.RootTemplate{runner.RootSystemctlStart, runner.RootSystemctlStop, runner.RootSystemctlRestart, runner.RootSystemctlShow}}},
		// M2-3 read-only views (unprivileged children, fixed argv).
		{Name: "services.timers.list", Scope: "services.read", Privilege: PrivUnprivilegedExec, Timeout: 15 * time.Second, Admission: AdmissionServicesRead,
			Description: "systemd timer units: schedule, last and next run, activated unit", Handle: timersList},
		{Name: "services.sockets.list", Scope: "services.read", Privilege: PrivUnprivilegedExec, Timeout: 15 * time.Second, Admission: AdmissionServicesRead,
			Description: "systemd socket units: listen addresses and activated units", Handle: socketsList},
		{Name: "services.unit.detail", Scope: "services.read", Privilege: PrivUnprivilegedExec, Timeout: 10 * time.Second, Admission: AdmissionServicesRead,
			Description: "One unit from the inventory: identity, unit-file origin, dependencies, last exit and restart counter (args: unit)",
			Handle:      unitDetail, AuditArgs: viewAuditArgs},
		{Name: "services.unit.contents", Scope: "services.files", Privilege: PrivUnprivilegedExec, Timeout: 10 * time.Second, Admission: AdmissionServicesRead,
			Description: "Read-only, redacted and size-capped unit file and drop-ins of one unit, as the service account can read them (args: unit)",
			Handle:      unitContents, AuditArgs: viewAuditArgs},
		// M2-3 boot-time enable/disable (ADR 0011; docs/m2/M2-3-DESIGN-REVIEW.md).
		// Plan reads [Install] as root in-process; apply is root-exec.
		{Name: "services.enablement.plan", Scope: "services.configure", Privilege: PrivRootRead, Timeout: 15 * time.Second, Admission: AdmissionControlPlan,
			Description: "Review enabling or disabling one .service unit at boot: policy, [Install] links, risk and a single-use plan token (args: unit, action)",
			Handle:      unitEnablementPlan, AuditArgs: enablementAuditArgs,
			Write: &WriteSpec{Phase: "plan", Risks: []string{RiskDisruptive}, LockDomain: "service:<unit id>+unit-files"}},
		{Name: "services.enablement.apply", Scope: "services.configure", Privilege: PrivRootExec, Timeout: 55 * time.Second, Admission: AdmissionControlApply,
			Description: "Execute a reviewed boot-time enable/disable with its plan token (no --now, no reload); journaled, verified by is-enabled and the links (args: unit, action, token)",
			Handle:      unitEnablementApply, AuditArgs: enablementAuditArgs,
			Write: &WriteSpec{Phase: "apply", Risks: []string{RiskDisruptive}, LockDomain: "service:<unit id>+unit-files",
				Templates: []runner.RootTemplate{runner.RootSystemctlEnable, runner.RootSystemctlDisable, runner.RootSystemctlIsEnabled,
					runner.RootSystemctlShowInstall, runner.RootSystemctlShow, runner.RootSystemctlShowManager}}},
		// Owner 2026-11-21: systemctl/systemd functions are in the production
		// admin. One scope, closed templates, not a shell. services.operate
		// and services.configure do not imply it.
		{Name: "services.systemctl.plan", Scope: "services.systemctl", Privilege: PrivNone, Timeout: 10 * time.Second, Admission: AdmissionControlPlan,
			Description: "Review one closed systemctl verb (unit, drop-in or host). Nothing is changed (args: action and, when the verb needs them, unit, wants, name, content)",
			Handle:      systemctlPlan, AuditArgs: systemctlAuditArgs,
			Write: &WriteSpec{Phase: "plan", Risks: []string{RiskDisruptive}, LockDomain: "systemd-manager"}},
		{Name: "services.systemctl.apply", Scope: "services.systemctl", Privilege: PrivRootExec, Timeout: 55 * time.Second, Admission: AdmissionControlApply,
			Description: "Execute a reviewed systemctl verb with its plan token. File-level verbs do not reload PID 1. Host power and daemon-reload are their own verbs (args: action, token, and the same fields as the plan)",
			Handle:      systemctlApply, AuditArgs: systemctlAuditArgs,
			Write: &WriteSpec{Phase: "apply", Risks: []string{RiskDisruptive}, LockDomain: "systemd-manager",
				Templates: systemctlTemplates}},
		{Name: "operations.journal.list", Scope: "audit.read", Privilege: PrivRootRead, Timeout: 5 * time.Second, Admission: AdmissionSystemRead,
			Description: "The 100 most recent privileged operations from the broker journal, including interrupted ones", Handle: journalList},
		// M2-6 (ADR 0011 extension, proposed): hostname and timezone.
		// Plan is unprivileged hostnamectl/timedatectl status; apply is root-exec.
		{Name: "host.settings.plan", Scope: "host.settings.apply", Privilege: PrivUnprivilegedExec, Timeout: 10 * time.Second, Admission: AdmissionControlPlan,
			Description: "Review setting the static host name, pretty host name and/or time zone: observed hostnamectl/timedatectl values, reversible risk, TLS/mDNS//etc/hosts warning and a single-use plan token",
			Handle:      hostSettingsPlan, AuditArgs: hostSettingsAuditArgs,
			Write: &WriteSpec{Phase: "plan", Risks: []string{RiskReversible}, LockDomain: "host-settings"}},
		{Name: "host.settings.apply", Scope: "host.settings.apply", Privilege: PrivRootExec, Timeout: 55 * time.Second, Admission: AdmissionControlApply,
			Description: "Execute a reviewed hostname/timezone change with its plan token; journaled, verified by reading hostnamectl/timedatectl back (args: requested fields and token)",
			Handle:      hostSettingsApply, AuditArgs: hostSettingsAuditArgs,
			Write: &WriteSpec{Phase: "apply", Risks: []string{RiskReversible}, LockDomain: "host-settings",
				Templates: []runner.RootTemplate{runner.RootHostnamectlSetStatic, runner.RootHostnamectlSetPretty, runner.RootTimedatectlSetTimezone,
					runner.RootHostnamectlStatus, runner.RootTimedatectlStatus, runner.RootTimedatectlListTimezones}}},
		// M4-1b (ADR 0008 Amendment 5, Proposed): read-only Software Center
		// queries, cache-only, unprivileged closed argv templates. No write.
		{Name: "packages.installed", Scope: "packages.read", Privilege: PrivUnprivilegedExec, Timeout: 30 * time.Second, Admission: AdmissionPackages,
			Description: "Installed packages of one distribution family, from the local package database (args: family)", Handle: packagesInstalled},
		{Name: "packages.updates", Scope: "packages.read", Privilege: PrivUnprivilegedExec, Timeout: 30 * time.Second, Admission: AdmissionPackages,
			Description: "Pending upgrades with old and new versions from the local cache, labelled with the metadata refresh time (args: family)", Handle: packagesUpdates},
		{Name: "packages.sources", Scope: "packages.read", Privilege: PrivUnprivilegedExec, Timeout: 30 * time.Second, Admission: AdmissionPackages,
			Description: "Configured repositories and package sources with third-party and unsigned flags (args: family)", Handle: packagesSources},
		{Name: "packages.search", Scope: "packages.read", Privilege: PrivUnprivilegedExec, Timeout: 30 * time.Second, Admission: AdmissionPackages,
			Description: "Search the local package cache of one family (args: family, q)", Handle: packagesSearch, AuditArgs: packagesAuditArgs},
		// M4 (owner 2026-11-24): APT settings and mirror writes. Plans read
		// files only; applies send the reviewed change to hc-apt-apply.
		{Name: "packages.aptconfig.read", Scope: "packages.read", Privilege: PrivUnprivilegedExec, Timeout: 15 * time.Second, Admission: AdmissionPackages,
			Description: "Effective APT tunables (apt-config dump) and the Homelab Control managed settings file", Handle: aptConfigRead},
		{Name: "packages.aptconfig.plan", Scope: "packages.configure", Privilege: PrivNone, Timeout: 10 * time.Second, Admission: AdmissionControlPlan,
			Description: "Review writing or removing the managed APT settings file; nothing is changed (args: tunables or reset)",
			Handle:      aptConfigPlan, AuditArgs: aptConfigAuditArgs,
			Write: &WriteSpec{Phase: "plan", Risks: []string{RiskReversible}, LockDomain: aptFilesLock}},
		{Name: "packages.aptconfig.apply", Scope: "packages.configure", Privilege: PrivUnprivilegedExec, Timeout: 40 * time.Second, Admission: AdmissionControlApply,
			Description: "Write or remove the reviewed managed APT settings file through hc-apt-apply, then read the effective values back (args: tunables or reset, token)",
			Handle:      aptConfigApply, AuditArgs: aptConfigAuditArgs,
			Write: &WriteSpec{Phase: "apply", Risks: []string{RiskReversible}, LockDomain: aptFilesLock}},
		{Name: "packages.mirrors.inventory", Scope: "packages.read", Privilege: PrivNone, Timeout: 10 * time.Second, Admission: AdmissionPackages,
			Description: "Vendor APT source entries with their role (archive, security, ports, other) and whether their mirror can be changed", Handle: aptMirrorInventory},
		{Name: "packages.mirror.plan", Scope: "packages.configure", Privilege: PrivNone, Timeout: 10 * time.Second, Admission: AdmissionControlPlan,
			Description: "Review changing the archive mirror of one vendor source file; nothing is changed (args: file, from, to)",
			Handle:      aptMirrorPlan, AuditArgs: aptMirrorAuditArgs,
			Write: &WriteSpec{Phase: "plan", Risks: []string{RiskReversible}, LockDomain: aptFilesLock}},
		{Name: "packages.mirror.apply", Scope: "packages.configure", Privilege: PrivNone, Timeout: 40 * time.Second, Admission: AdmissionControlApply,
			Description: "Change the reviewed archive URI through hc-apt-apply; signing keys, suites and security entries are not touched (args: file, from, to, token)",
			Handle:      aptMirrorApply, AuditArgs: aptMirrorAuditArgs,
			Write: &WriteSpec{Phase: "apply", Risks: []string{RiskReversible}, LockDomain: aptFilesLock}},
		{Name: "packages.simulation", Scope: "packages.read", Privilege: PrivUnprivilegedExec, Timeout: 30 * time.Second, Admission: AdmissionPackages,
			Description: "Simulate one Debian/Ubuntu APT action without root, downloads or package writes", Handle: packagesSimulation, AuditArgs: packagesSimulationAuditArgs},
		// MergerFS: read-only snapraid status through the root helper socket
		// (SnapRAID locks the array for status). No client path, no --conf, no
		// sync/diff/fix/scrub/smart. Shares the services-read admission bucket.
		{Name: "mergerfs.snapraid.status", Scope: "mergerfs.read", Privilege: PrivRootRead, Timeout: 60 * time.Second, Admission: AdmissionServicesRead,
			Description: "Read snapraid status through the helper socket (argv exactly status; default configuration). Per-disk table and summary; the scrub graph and paths are omitted", Handle: snapraidStatus},
		// MergerFS writes go to the opt-in helper socket. The broker does not
		// mount and does not run snapraid sync/scrub/fix. mergerfs.read does
		// not grant these. configure and maintain do not grant each other.
		// M9-2 guided drive replacement (owner 2026-11-27; ADR 0008 Amendment
		// 21). storage.replace is not a default and is not implied by any read
		// scope. hc-storage-replace re-plans and runs the reviewed commands.
		{Name: "storage.replace.plan", Scope: "storage.replace", Privilege: PrivNone, Timeout: 2 * time.Minute, Admission: AdmissionControlPlan,
			Description: "Review a drive replacement (zpool replace, mdadm, btrfs replace) through hc-storage-replace. Nothing is run",
			Handle:      replacePlan, AuditArgs: replaceAuditArgs,
			Write: &WriteSpec{Phase: "plan", Risks: []string{RiskDestructive}, LockDomain: "storage-replace:<technology>:<target>"}},
		{Name: "storage.replace.apply", Scope: "storage.replace", Privilege: PrivNone, Timeout: 8 * time.Minute, Admission: AdmissionControlApply,
			Description: "Run a reviewed drive replacement through hc-storage-replace after the checks pass again and the new disk's serial is typed",
			Handle:      replaceApply, AuditArgs: replaceAuditArgs,
			Write: &WriteSpec{Phase: "apply", Risks: []string{RiskDestructive}, LockDomain: "storage-replace:<technology>:<target>"}},
		{Name: "mergerfs.pool.plan", Scope: "mergerfs.configure", Privilege: PrivNone, Timeout: 10 * time.Second, Admission: AdmissionControlPlan,
			Description: "Review mounting existing directories or saving an fstab line and snapraid.conf. Nothing is changed",
			Handle:      mergerfsPlan(mergerfsPoolPlan), AuditArgs: mergerfsAuditArgs,
			Write: &WriteSpec{Phase: "plan", Risks: []string{RiskDisruptive}, LockDomain: mergerfsArrayLock}},
		{Name: "mergerfs.pool.apply", Scope: "mergerfs.configure", Privilege: PrivRootRead, Timeout: 90 * time.Second, Admission: AdmissionControlApply,
			Description: "Mount a reviewed pool or save its definition through the helper socket. Disks are not formatted",
			Handle:      mergerfsApply(mergerfsPoolOp), AuditArgs: mergerfsAuditArgs,
			Write: &WriteSpec{Phase: "apply", Risks: []string{RiskDisruptive}, LockDomain: mergerfsArrayLock}},
		{Name: "mergerfs.maintain.plan", Scope: "mergerfs.maintain", Privilege: PrivNone, Timeout: 10 * time.Second, Admission: AdmissionControlPlan,
			Description: "Review snapraid sync, scrub, or fix -m -f. Nothing is changed",
			Handle:      mergerfsPlan(mergerfsKeepPlan), AuditArgs: mergerfsAuditArgs,
			Write: &WriteSpec{Phase: "plan", Risks: []string{RiskDisruptive}, LockDomain: mergerfsArrayLock}},
		{Name: "mergerfs.maintain.apply", Scope: "mergerfs.maintain", Privilege: PrivRootRead, Timeout: 90 * time.Second, Admission: AdmissionControlApply,
			Description: "Run a reviewed snapraid sync, scrub, or filtered recovery through the helper socket. Sync and scrub stop when a disk is missing or files were removed",
			Handle:      mergerfsApply(mergerfsMaintainOp), AuditArgs: mergerfsAuditArgs,
			Write: &WriteSpec{Phase: "apply", Risks: []string{RiskDisruptive}, LockDomain: mergerfsArrayLock}},
		// M2-4 O-1 (owner-approved implementation/isolated validation): the
		// broker is only a bounded client of the root-only socket-activated
		// probe helper. It enumerates block names and relays a closed request;
		// it never opens a device or runs blkid itself. The helper's native LVM
		// reader is the default LVM path (no lvs/pvs execution).
		{Name: "storage.probe", Scope: "storage.probe", Privilege: PrivRootRead, Timeout: helperOpTimeout(""), Admission: AdmissionProbe,
			Description: "On-demand read-only storage tools through hc-storage-probe: lsblk, smartctl (never wakes a disk in standby), pvs/lvs --readonly", Handle: storageProbe},
		// M7 ZFS: zpool list/status and zfs list through the read-only helper
		// (owner 2026-11-25). Module "zfs" gates it by the zfs. prefix.
		{Name: "zfs.status", Scope: "zfs.read", Privilege: PrivRootRead, Timeout: helperOpTimeout(storagetools.ScopeZFS), Admission: AdmissionSystemRead,
			Description: "OpenZFS pools (health, capacity, scrub, vdev tree with error counters) and datasets: zpool list/status and zfs list through hc-storage-probe", Handle: zfsStatus},
		// M7 Btrfs: filesystem usage, device stats, scrub status and subvolume
		// list per mounted filesystem through the read-only helper (owner
		// 2026-11-25). Module "btrfs" gates it by the btrfs. prefix.
		{Name: "btrfs.status", Scope: "btrfs.read", Privilege: PrivRootRead, Timeout: helperOpTimeout(storagetools.ScopeBtrfs), Admission: AdmissionSystemRead,
			Description: "Btrfs filesystems (allocation by profile and device, device error counters, scrub status, subvolumes): btrfs-progs through hc-storage-probe", Handle: btrfsStatus},
		// M7 Software RAID: mdadm --detail for each array in /proc/mdstat
		// through the read-only helper (owner 2026-11-25). Module "mdadm"
		// gates it by the mdadm. prefix.
		{Name: "mdadm.status", Scope: "mdadm.read", Privilege: PrivRootRead, Timeout: helperOpTimeout(storagetools.ScopeMd), Admission: AdmissionSystemRead,
			Description: "Software RAID arrays (state, active/failed/spare counts, rebuild progress, member roles): mdadm --detail through hc-storage-probe", Handle: mdadmStatus},
		// M7 LVM: pvs, lvs and vgs through the read-only helper (owner
		// 2026-11-25). Module "lvm" gates it by the lvm. prefix.
		{Name: "lvm.status", Scope: "lvm.read", Privilege: PrivRootRead, Timeout: helperOpTimeout(storagetools.ScopeLVM), Admission: AdmissionSystemRead,
			Description: "LVM volume groups, logical volumes and physical volumes: pvs, lvs and vgs --readonly --nolocking through hc-storage-probe", Handle: lvmStatus},
		// M7 ext4 and XFS: tune2fs -l and xfs_info through the read-only
		// helper. Modules "ext4" and "xfs" gate them by prefix.
		{Name: "ext4.status", Scope: "ext4.read", Privilege: PrivRootRead, Timeout: helperOpTimeout(storagetools.ScopeExt4), Admission: AdmissionSystemRead,
			Description: "Mounted ext4 superblocks (state, error record, mount counts, features, block and inode counts): tune2fs -l through hc-storage-probe", Handle: ext4Status},
		{Name: "xfs.status", Scope: "xfs.read", Privilege: PrivRootRead, Timeout: helperOpTimeout(storagetools.ScopeXFS), Admission: AdmissionSystemRead,
			Description: "Mounted XFS geometry and features: xfs_info (xfs_spaceman -c info) through hc-storage-probe", Handle: xfsStatus},
		// M11 (ADR 0008 Amendment 9, Proposed): read-only networking. In-process
		// root reads of fixed /proc and config paths; the firewall op also runs
		// one fixed unprivileged systemctl show. No live ruleset, no writes.
		{Name: "network.ports.list", Scope: "networking.ports.read", Privilege: PrivRootRead, Timeout: 10 * time.Second, Admission: AdmissionSystemRead,
			Description: "Host-wide listening TCP and bound UDP sockets of the host network namespace with owning account, process, unit and container", Handle: networkPortsList},
		// The live ruleset comes from the opt-in hc-net-probe helper (nft);
		// the broker only dials its socket (owner 2026-11-27).
		{Name: "network.firewall.config", Scope: "networking.firewall.read", Privilege: PrivRootRead, Timeout: 30 * time.Second, Admission: AdmissionSystemRead,
			Description: "Active firewall backend (firewalld, ufw, nftables or iptables), its saved configuration, and the live kernel ruleset from nft through hc-net-probe when that helper is enabled", Handle: networkFirewallConfig},
		// M12-1 (ADR 0008 Amendment 22, Proposed): read-only Docker views.
		// No broker privilege: the ops only dial the opt-in hc-docker-probe
		// helper, which alone opens Docker sockets and sends GET requests.
		{Name: "docker.endpoints.list", Scope: "docker.read", Privilege: PrivNone, Timeout: 40 * time.Second, Admission: AdmissionSystemRead,
			Description: "Configured Docker endpoints (rootful system daemon by default, optional rootless daemons) and whether each answers, through hc-docker-probe when that helper is enabled", Handle: dockerEndpointsList},
		{Name: "docker.inventory", Scope: "docker.read", Privilege: PrivNone, Timeout: 40 * time.Second, Admission: AdmissionServicesRead,
			Description: "Read-only inventory of one configured Docker endpoint: Compose projects with owner classification, containers, images, volumes and networks. Environment, commands and labels outside the Compose allowlist are never returned",
			Handle:      dockerInventory, AuditArgs: dockerInventoryAuditArgs},
		{Name: "docker.onboarding.detect", Scope: "docker.read", Privilege: PrivNone, Timeout: 40 * time.Second, Admission: AdmissionServicesRead,
			Description: "Docker onboarding detect step: installed components, reachable daemons, existing Compose projects and suggested presets (appdata and stacks roots, PUID/PGID/TZ/UMASK, proxy networks). Changes nothing", Handle: dockerOnboardingDetect},
		// M12-2 (ADR 0008 Amendment 23, Proposed): Compose lifecycle, adoption
		// and the YAML/ENV editor. No broker privilege: the ops dial the opt-in
		// hc-docker-compose helper, which resolves the project afresh and runs
		// only closed docker compose templates. docker.operate, docker.configure
		// and docker.destroy are known scopes, never defaults.
		{Name: "docker.project.source", Scope: "docker.configure", Privilege: PrivNone, Timeout: 40 * time.Second, Admission: AdmissionServicesRead,
			Description: "A Compose project's files for the editor: compose files and .env with every value masked, file hashes, owner and adoption state, through hc-docker-compose. Changes nothing",
			Handle:      dockerProjectSource, AuditArgs: composeAuditArgs},
		{Name: "docker.project.reveal", Scope: "docker.configure", Privilege: PrivNone, Timeout: 40 * time.Second, Admission: AdmissionServicesRead,
			Description: "One .env value of a Compose project, after a password re-entry; the value is never journaled or audited",
			Handle:      dockerProjectReveal, AuditArgs: composeAuditArgs},
		{Name: "docker.project.lifecycle.plan", Scope: "docker.operate", Privilege: PrivNone, Timeout: 2 * time.Minute, Admission: AdmissionControlPlan,
			Description: "Review up, down (never with volumes), restart, stop, start, pull or recreate of one service of a HomeControl-owned or adopted Compose project. Nothing is run",
			Handle:      composePlan(composeinfo.KindLifecycle), AuditArgs: composeAuditArgs,
			Write: &WriteSpec{Phase: "plan", Risks: []string{RiskReversible, RiskDisruptive}, LockDomain: "docker-project:<endpoint>/<project>"}},
		{Name: "docker.project.lifecycle.apply", Scope: "docker.operate", Privilege: PrivNone, Timeout: 12 * time.Minute, Admission: AdmissionControlApply,
			Description: "Run a reviewed Compose lifecycle action through hc-docker-compose after the project is resolved again and its digest matches",
			Handle:      composeApply(composeinfo.KindLifecycle), AuditArgs: composeAuditArgs,
			Write: &WriteSpec{Phase: "apply", Risks: []string{RiskReversible, RiskDisruptive}, LockDomain: "docker-project:<endpoint>/<project>"}},
		{Name: "docker.project.destroy.plan", Scope: "docker.destroy", Privilege: PrivNone, Timeout: 2 * time.Minute, Admission: AdmissionControlPlan,
			Description: "Review docker compose down --volumes of a HomeControl-owned or adopted project: lists every named volume that would be deleted. Nothing is run",
			Handle:      composePlan(composeinfo.KindDestroy), AuditArgs: composeAuditArgs,
			Write: &WriteSpec{Phase: "plan", Risks: []string{RiskDestructive}, LockDomain: "docker-project:<endpoint>/<project>"}},
		{Name: "docker.project.destroy.apply", Scope: "docker.destroy", Privilege: PrivNone, Timeout: 5 * time.Minute, Admission: AdmissionControlApply,
			Description: "Run a reviewed docker compose down --volumes after step-up and the typed project name",
			Handle:      composeApply(composeinfo.KindDestroy), AuditArgs: composeAuditArgs,
			Write: &WriteSpec{Phase: "apply", Risks: []string{RiskDestructive}, LockDomain: "docker-project:<endpoint>/<project>"}},
		{Name: "docker.project.adopt.plan", Scope: "docker.configure", Privilege: PrivNone, Timeout: 90 * time.Second, Admission: AdmissionControlPlan,
			Description: "Review adoption of another manager's Compose project: the directory and the SHA-256 of its compose files and .env. Nothing is recorded",
			Handle:      composePlan(composeinfo.KindAdopt), AuditArgs: composeAuditArgs,
			Write: &WriteSpec{Phase: "plan", Risks: []string{RiskReversible}, LockDomain: "docker-project:<endpoint>/<project>"}},
		{Name: "docker.project.adopt.apply", Scope: "docker.configure", Privilege: PrivNone, Timeout: 90 * time.Second, Admission: AdmissionControlApply,
			Description: "Record a reviewed adoption in hc-docker-compose's adoption record; the project's files are not touched",
			Handle:      composeApply(composeinfo.KindAdopt), AuditArgs: composeAuditArgs,
			Write: &WriteSpec{Phase: "apply", Risks: []string{RiskReversible}, LockDomain: "docker-project:<endpoint>/<project>"}},
		{Name: "docker.project.edit.plan", Scope: "docker.configure", Privilege: PrivNone, Timeout: 2 * time.Minute, Admission: AdmissionControlPlan,
			Description: "Review a change to one compose file or to .env keys: diff (keys only for .env), base hash check and docker compose config --quiet on the candidate. Nothing is written",
			Handle:      composePlan(composeinfo.KindEdit), AuditArgs: composeAuditArgs,
			Write: &WriteSpec{Phase: "plan", Risks: []string{RiskReversible}, LockDomain: "docker-project:<endpoint>/<project>"}},
		{Name: "docker.project.edit.apply", Scope: "docker.configure", Privilege: PrivNone, Timeout: 2 * time.Minute, Admission: AdmissionControlApply,
			Description: "Write a reviewed compose or .env change with a root-only backup, after the base hash and validation pass again",
			Handle:      composeApply(composeinfo.KindEdit), AuditArgs: composeAuditArgs,
			Write: &WriteSpec{Phase: "apply", Risks: []string{RiskReversible}, LockDomain: "docker-project:<endpoint>/<project>"}},
		// M12-2 (owner 2026-12-18; ADR 0008 Amendment 24, Proposed): onboarding
		// directories and ownership/permission fixes. No broker privilege: the
		// ops dial the opt-in hc-files-perms helper, which alone holds
		// CAP_CHOWN/CAP_FOWNER and re-resolves every {root, path} selection.
		{Name: "docker.onboarding.plan", Scope: "docker.configure", Privilege: PrivNone, Timeout: filesPermsHelperBudget + 20*time.Second, Admission: AdmissionControlPlan,
			Description: "Review the Docker onboarding directories (stacks, appdata, data tree, extra roots) with their planned owner and mode; nothing is created",
			Handle:      dockerOnboardingPlan, AuditArgs: dockerOnboardingAuditArgs,
			Write: &WriteSpec{Phase: "plan", Risks: []string{RiskReversible}, LockDomain: dockerOnboardingLock}},
		{Name: "docker.onboarding.apply", Scope: "docker.configure", Privilege: PrivNone, Timeout: 2*filesPermsHelperBudget + 20*time.Second, Admission: AdmissionControlApply,
			Description: "Create the reviewed missing onboarding directories with the preset owner and mode through hc-files-perms and verify them; existing directories are not changed",
			Handle:      dockerOnboardingApply, AuditArgs: dockerOnboardingAuditArgs,
			Write: &WriteSpec{Phase: "apply", Risks: []string{RiskReversible}, LockDomain: dockerOnboardingLock}},
		{Name: "files.permissions.check", Scope: "files.read", Privilege: PrivNone, Timeout: filesPermsHelperBudget + 20*time.Second, Admission: AdmissionServicesRead,
			Description: "Read-only ownership and permission report for selections under the file manager's roots: entries that match, would change or are skipped (symlinks, mount points, other owners). Changes nothing",
			Handle:      filesPermsCheck, AuditArgs: filesPermsAuditArgs},
		{Name: "files.permissions.plan", Scope: "files.write", Privilege: PrivNone, Timeout: filesPermsHelperBudget + 20*time.Second, Admission: AdmissionControlPlan,
			Description: "Review changing owner, group and mode under the file manager's roots (optionally recursive); protected system paths and symlinks are refused. Nothing is changed",
			Handle:      filesPermsPlan, AuditArgs: filesPermsAuditArgs,
			Write: &WriteSpec{Phase: "plan", Risks: []string{RiskDisruptive}, LockDomain: filesPermsLock}},
		{Name: "files.permissions.apply", Scope: "files.write", Privilege: PrivNone, Timeout: filesPermsHelperBudget + 20*time.Second, Admission: AdmissionControlApply,
			Description: "Change owner, group and mode of the reviewed selections through hc-files-perms after password re-entry; reports changed, skipped and failed counts (no rollback)",
			Handle:      filesPermsApply, AuditArgs: filesPermsAuditArgs,
			Write: &WriteSpec{Phase: "apply", Risks: []string{RiskDisruptive}, LockDomain: filesPermsLock}},
		// ext4 format (owner 2026-11-23) and GPT partition writes run in
		// hc-storage-apply (ADR 0019). The broker holds no device access; the
		// helper re-reads the disk and runs only its closed grammar.
		// ext4.read does not grant format.
		{Name: "ext4.format.plan", Scope: "ext4.format", Privilege: PrivNone, Timeout: 30 * time.Second, Admission: AdmissionControlPlan,
			Description: "Review a quiet ext4 format of one by-id disk through hc-storage-apply: persist identity, block device, unmounted, no holders, destructive risk and a single-use plan token. Nothing is formatted",
			Handle:      ext4FormatPlan, AuditArgs: ext4FormatAuditArgs,
			Write: &WriteSpec{Phase: "plan", Risks: []string{RiskDestructive}, LockDomain: "storage-apply:<identity>"}},
		{Name: "ext4.format.apply", Scope: "ext4.format", Privilege: PrivNone, Timeout: 10 * time.Minute, Admission: AdmissionControlApply,
			Description: "Format one reviewed by-id disk with mkfs.ext4, mkfs.xfs or mkfs.btrfs -q through hc-storage-apply. Requires the plan token, password re-entry, and a fresh block-device check immediately before exec. No -F",
			Handle:      ext4FormatApply, AuditArgs: ext4FormatAuditArgs,
			Write: &WriteSpec{Phase: "apply", Risks: []string{RiskDestructive}, LockDomain: "storage-apply:<identity>"}},
		{Name: "storage.partition.plan", Scope: "storage.partition", Privilege: PrivNone, Timeout: 30 * time.Second, Admission: AdmissionControlPlan,
			Description: "Review a GPT partition of one whole by-id disk through hc-storage-apply. Nothing is partitioned or formatted",
			Handle:      partApplyPlan, AuditArgs: partApplyAuditArgs,
			Write: &WriteSpec{Phase: "plan", Risks: []string{RiskDestructive}, LockDomain: "storage-apply:<identity>"}},
		{Name: "storage.partition.apply", Scope: "storage.partition", Privilege: PrivNone, Timeout: 5 * time.Minute, Admission: AdmissionControlApply,
			Description: "Write one reviewed GPT layout with sfdisk through hc-storage-apply. Requires the plan token, password re-entry, and a fresh block-device check immediately before exec; reads the table back. No format",
			Handle:      partApplyApply, AuditArgs: partApplyAuditArgs,
			Write: &WriteSpec{Phase: "apply", Risks: []string{RiskDestructive}, LockDomain: "storage-apply:<identity>"}},
		// Persistent ext4 mounts under /mnt and /srv (S4): one managed
		// /etc/fstab line, mounted by systemd. storage.mount is its own scope;
		// partition and format do not grant it, and it grants neither.
		{Name: "storage.mount.plan", Scope: "storage.mount", Privilege: PrivNone, Timeout: 30 * time.Second, Admission: AdmissionControlPlan,
			Description: "Review a persistent mount of one ext4 by-id disk or partition under /mnt or /srv through hc-storage-apply. Nothing is mounted or written",
			Handle:      storageMountPlan, AuditArgs: mountAuditArgs,
			Write: &WriteSpec{Phase: "plan", Risks: []string{RiskDisruptive}, LockDomain: "storage-apply:<identity>"}},
		{Name: "storage.mount.apply", Scope: "storage.mount", Privilege: PrivNone, Timeout: 4 * time.Minute, Admission: AdmissionControlApply,
			Description: "Add the reviewed /etc/fstab line (backup kept) and mount it with systemctl start through hc-storage-apply. Requires the plan token and password re-entry; reads the mount back and rolls back a mount that does not come up",
			Handle:      storageMountApply, AuditArgs: mountAuditArgs,
			Write: &WriteSpec{Phase: "apply", Risks: []string{RiskDisruptive}, LockDomain: "storage-apply:<identity>"}},
		{Name: "storage.unmount.plan", Scope: "storage.mount", Privilege: PrivNone, Timeout: 30 * time.Second, Admission: AdmissionControlPlan,
			Description: "Review removing a mount that Homelab Control added under /mnt or /srv. Nothing is unmounted or written",
			Handle:      storageUnmountPlan, AuditArgs: unmountAuditArgs,
			Write: &WriteSpec{Phase: "plan", Risks: []string{RiskDisruptive}, LockDomain: "storage-apply:mount:<path>"}},
		{Name: "storage.unmount.apply", Scope: "storage.mount", Privilege: PrivNone, Timeout: 3 * time.Minute, Admission: AdmissionControlApply,
			Description: "Unmount a reviewed managed mount with systemctl stop and remove its /etc/fstab line (backup kept) through hc-storage-apply. Requires the plan token and password re-entry; fstab is not changed while the path is still mounted",
			Handle:      storageUnmountApply, AuditArgs: unmountAuditArgs,
			Write: &WriteSpec{Phase: "apply", Risks: []string{RiskDisruptive}, LockDomain: "storage-apply:mount:<path>"}},
		// LVM RAID create (S3): erases every named disk. storage.lvm is its own
		// scope; no other storage scope grants it.
		{Name: "storage.lvm.create.plan", Scope: "storage.lvm", Privilege: PrivNone, Timeout: 40 * time.Second, Admission: AdmissionControlPlan,
			Description: "Review creating an LVM RAID volume group (raid1, raid5, raid6, raid10) on blank whole by-id disks, optionally with one SSD cache, through hc-storage-apply. Nothing is written",
			Handle:      lvmCreatePlan, AuditArgs: lvmCreateAuditArgs,
			Write: &WriteSpec{Phase: "plan", Risks: []string{RiskDestructive}, LockDomain: "storage-apply:lvm:<vg>"}},
		{Name: "storage.lvm.create.apply", Scope: "storage.lvm", Privilege: PrivNone, Timeout: 27 * time.Minute, Admission: AdmissionControlApply,
			Description: "Run the reviewed LVM create (pvcreate, vgcreate, lvcreate, optional cache) through hc-storage-apply. Requires the plan token and password re-entry; reads the volume group and the volume back; stops at the first failure",
			Handle:      lvmCreateApply, AuditArgs: lvmCreateAuditArgs,
			Write: &WriteSpec{Phase: "apply", Risks: []string{RiskDestructive}, LockDomain: "storage-apply:lvm:<vg>"}},
	}
	m := make(map[string]Op, len(ops))
	for _, o := range ops {
		if !proto.ValidOpName(o.Name) {
			panic("invalid op name " + o.Name)
		}
		m[o.Name] = o
	}
	return m
}

// noArgs is the typed argument struct for argument-free ops: any field is rejected.
type noArgs struct{}

func requireNoArgs(raw json.RawMessage) error {
	var a noArgs
	if err := proto.DecodeArgs(raw, &a); err != nil {
		return &proto.Error{Code: proto.CodeBadRequest, Message: "this operation takes no arguments"}
	}
	return nil
}

type infoResult struct {
	Version  string   `json:"version"`
	Protocol int      `json:"protocol"`
	Ops      []OpInfo `json:"ops"`
	Exec     []string `json:"exec_available"`
	// SystemdBooted mirrors sd_booted(): /run/systemd/system exists only when
	// systemd is PID 1. systemctl may be installed on hosts that do not run it.
	SystemdBooted bool `json:"systemd_booted"`
	// WritesAvailable is false when the operation journal could not be opened.
	WritesAvailable bool `json:"writes_available"`
	// DisabledModules lists modules the administrator disabled; their ops are
	// omitted from Ops and refused.
	DisabledModules []string `json:"disabled_modules,omitempty"`
	ModulesReason   string   `json:"modules_reason,omitempty"`
}

func brokerInfo(_ context.Context, env *Env, raw json.RawMessage) (any, error) {
	if err := requireNoArgs(raw); err != nil {
		return nil, err
	}
	res := infoResult{Version: env.Version, Protocol: proto.Version}
	res.DisabledModules, res.ModulesReason = env.Modules.Disabled(), env.Modules.Reason
	for _, o := range Registry() {
		if !env.Modules.Enabled(modules.ForOp(o.Name)) {
			continue
		}
		res.Ops = append(res.Ops, OpInfo{Name: o.Name, Scope: o.Scope, Privilege: o.Privilege, Description: o.Description})
	}
	sort.Slice(res.Ops, func(i, j int) bool { return res.Ops[i].Name < res.Ops[j].Name })
	res.WritesAvailable = env.Writes != nil
	for _, b := range []string{"systemctl", "journalctl", "hostnamectl", "timedatectl", "dpkg-query", "apt-cache", "apt", "rpm", "dnf", "zypper", "pacman"} {
		if env.Runner != nil && env.Runner.Available(b) {
			res.Exec = append(res.Exec, b)
		}
	}
	if fi, err := os.Stat(env.Roots.Path("/run/systemd/system")); err == nil && fi.IsDir() {
		res.SystemdBooted = true
	}
	return res, nil
}

// readFixed reads a fixed path without following a final symlink, requiring a
// regular file, bounded by limit bytes.
func readFixed(path string, limit int64) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: not a regular file", path)
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("%s: larger than %d bytes", path, limit)
	}
	return b, nil
}

func isNotExist(err error) bool { return errors.Is(err, os.ErrNotExist) }

func clean(s string, max int) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, strings.TrimSpace(s))
	if len(s) > max {
		s = s[:max]
	}
	return s
}
