// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package auth

import (
	"context"
	"fmt"
	"sort"

	"homelab-control/backend/internal/sysaccount"
)

// Scope names are enforced server-side on every endpoint. The full catalogue
// is defined in docs/project/03-SECURITY-AND-OPERATIONS.md; M0 only grants and
// uses system.read.
const (
	// ScopeNetworkingProxyRead allows Traefik inspection and pure label previews.
	// It never authorizes writing dynamic YAML. Not granted by default.
	ScopeNetworkingProxyRead = "networking.proxy.read"
	// ScopeNetworkingProxyApply writes CORE-generated file-provider YAML into an
	// administrator-configured Traefik dynamic directory. It never enables the
	// Docker provider, ACME, or Compose label apply. Not granted by default and
	// never implied by networking.proxy.read.
	ScopeNetworkingProxyApply = "networking.proxy.apply"
	ScopeComposeRead          = "docker.compose.read"
	// ScopePlatformsRead lists administrator-registered container platforms
	// (no connection details). Each platform additionally requires its own
	// family scope: docker.compose.read, podman.read or kubernetes.read. No
	// platform scope implies another. Not granted by default.
	ScopePlatformsRead  = "platforms.read"
	ScopePodmanRead     = "podman.read"
	ScopeKubernetesRead = "kubernetes.read"
	// ScopeStorageRead allows storage metadata and identifying labels. Never granted by default.
	ScopeStorageRead = "storage.read"
	// ScopeStorageProbe triggers the on-demand native storage probe (O-1), which
	// wakes disks to read blkid/LVM signatures. Never granted by default; it is
	// a separate, explicit action scope.
	ScopeStorageProbe = "storage.probe"
	ScopeSystemRead   = "system.read"   // overview and host settings
	ScopeServicesRead = "services.read" // systemd unit list (M1)
	ScopeHardwareRead = "hardware.read" // hardware inventory incl. DMI serials (M1)
	// ScopeServicesLogs allows reading service journal entries, which can
	// contain sensitive data.
	ScopeServicesLogs = "services.logs"
	// ScopeAuditRead allows reading the API audit trail (who signed in, what
	// was denied, which logs were read).
	ScopeAuditRead = "audit.read"
	// ScopeServicesOperate allows start/stop/restart of systemd services
	// through plan → confirm → execute (M2-2, ADR 0011).
	ScopeServicesOperate = "services.operate"
	// ScopeServicesConfigure allows persistent changes to systemd services:
	// boot-time enable/disable through plan → confirm → execute (M2-3, ADR
	// 0011). Never implied by services.operate (no scope implies another).
	ScopeServicesConfigure = "services.configure"
	// ScopeServicesFiles allows reading unit file and drop-in contents
	// (M2-3, owner authorization 2026-11-05). Unit files can contain
	// credentials and other sensitive configuration; redaction is heuristic.
	// Not implied by services.logs, services.read, services.operate or services.configure
	// (no scope implies another).
	ScopeServicesFiles = "services.files"
	// ScopeServicesSystemctl allows the closed systemctl verbs (mask, drop-in,
	// daemon-reload, host power, and the other templates on
	// services.systemctl). Owner 2026-11-21: these are in the production
	// admin. Not implied by services.operate or services.configure. Loading
	// an existing users file never adds it.
	ScopeServicesSystemctl = "services.systemctl"
	// ScopeHostSettingsPreview allows previewing hostname and timezone
	// changes (M2-6). A preview never changes the host, and this scope never
	// authorizes plan or apply.
	ScopeHostSettingsPreview = "host.settings.preview"
	// ScopeHostSettingsApply allows plan → confirm → execute of hostname and
	// timezone changes (M2-6, ADR 0011). Never implied by host.settings.preview or system.read.
	ScopeHostSettingsApply = "host.settings.apply"
	// ScopeLayoutManage allows editing the application-owned manual drive-bay
	// layout in state.db (M2-5 Stage A, D-7). It changes no host state. storage.read does not imply it, and it does not imply
	// storage.read (assigning a drive additionally requires storage.read).
	ScopeLayoutManage = "layout.manage"
	// ScopeFilesRead allows listing and statting entries under administrator
	// allow-listed confined roots (file-manager first checkpoint). It also
	// grants content read and download in the write slice (2026-11-20). It
	// never grants writes. not implied by system.read,
	// layout.manage, host.settings.preview, host.settings.apply, storage.read
	// or services.files (services.files stays unit-file contents).
	ScopeFilesRead = "files.read"
	// ScopeFilesWrite allows content write/replace, upload, create and rename
	// inside administrator allow-listed confined roots (2026-11-20, ADR 0012
	// amendment). Implied by no other scope,
	// including files.read (reading never implies writing) and services.files.
	ScopeFilesWrite = "files.write"
	// ScopeFilesDestroy allows deleting a file or empty directory inside an
	// allow-listed confined root through plan → confirm (2026-11-20, ADR 0012
	// amendment, ADR 0011 pattern). Implied by no
	// other scope, including files.write.
	ScopeFilesDestroy = "files.destroy"
	// ScopePackagesRead allows read-only Software Center queries (M4-1b):
	// search, installed list, pending-update preview and configured sources,
	// all from the local cache with no network and no writes. Implied by no other scope. packages.manage stays
	// reserved for the separately reviewed write ADR and is not granted here.
	ScopePackagesRead = "packages.read"
	// ScopePackagesConfigure allows the APT settings file and archive mirror
	// changes (owner 2026-11-24) through plan → confirm, and the mirror speed
	// probe. It installs, removes and refreshes nothing. Implied by no other scope; it does not imply packages.read.
	ScopePackagesConfigure = "packages.configure"
	// ScopeMergerFSRead allows the read-only MergerFS inventory and
	// mergerfs.snapraid.status. It does not grant pool, sync, scrub, or
	// recovery operations. Implied by nothing,
	// including storage.read, mergerfs.configure, and mergerfs.maintain.
	ScopeMergerFSRead = "mergerfs.read"
	// ScopeMergerFSConfigure allows pool mount and saving fstab plus
	// snapraid.conf. It does not grant sync, scrub, or fix, and it is not
	// implied by mergerfs.read.
	ScopeMergerFSConfigure = "mergerfs.configure"
	// ScopeMergerFSMaintain allows snapraid sync, scrub, and filtered
	// recovery (fix -m -f). It does not grant mount or configuration writes,
	// and it is not implied by mergerfs.read.
	ScopeMergerFSMaintain = "mergerfs.maintain"
	// ScopeZFSRead allows the read-only OpenZFS inventory (M7 first
	// checkpoint): observed zfs mounts and zfs/zpool binary presence, with
	// no writes, no broker ops, and no zpool/zfs execution. Implied by nothing, including storage.read.
	ScopeZFSRead = "zfs.read"
	// ScopeLVMRead allows the read-only LVM inventory (M7 first checkpoint):
	// observed device-mapper names whose uuid starts with LVM- and lvm
	// binary presence, with no writes, no broker ops, and no lvm execution.
	// implied by nothing, including storage.read.
	ScopeLVMRead = "lvm.read"
	// ScopeBtrfsRead allows the read-only Btrfs inventory (M7 first
	// checkpoint): observed btrfs mounts and btrfs binary presence, with
	// no writes, no broker ops, and no btrfs execution. Implied by nothing, including storage.read.
	// RAID5/6 is not offered.
	ScopeBtrfsRead = "btrfs.read"
	// ScopeExt4Read allows the read-only ext4 inventory (M7 first
	// checkpoint): observed ext4 mounts and dumpe2fs binary presence.
	// It does not format a disk and does not imply ScopeExt4Format. Implied by nothing, including storage.read.
	ScopeExt4Read = "ext4.read"
	// ScopeExt4Format allows ext4.format plan/apply (one quiet ext4 format of
	// one by-id disk). Implied by nothing, including
	// ext4.read and storage.read.
	ScopeExt4Format = "ext4.format"
	// ScopeStoragePartition allows storage.partition plan/apply (one GPT
	// label on one whole by-id disk). It does not format. Implied by nothing, including storage.read and
	// ext4.format.
	ScopeStoragePartition = "storage.partition"
	// ScopeStorageReplace allows storage.replace plan/apply (M9-2): running a
	// reviewed zpool replace, mdadm or btrfs replace through
	// hc-storage-replace. It overwrites the new disk. Implied by nothing, including storage.read and the read scopes.
	ScopeStorageReplace = "storage.replace"
	// ScopeStorageMount allows storage.mount and storage.unmount plan/apply: a
	// persistent ext4 mount under /mnt or /srv through one managed /etc/fstab
	// line, and removing such a mount. It does not partition or format. Implied
	// by nothing, including storage.read.
	ScopeStorageMount = "storage.mount"
	// ScopeStorageLVM allows storage.lvm.create plan/apply: erasing blank whole
	// disks to build an LVM RAID volume group, optionally with an SSD cache.
	// Implied by nothing, including storage.read and the other storage scopes.
	ScopeStorageLVM = "storage.lvm"
	// ScopeMdadmRead allows the read-only Linux software RAID inventory:
	// /proc/mdstat array lines and mdadm binary presence, with no writes, no
	// broker ops, and no mdadm execution. Implied by
	// nothing, including storage.read.
	ScopeMdadmRead = "mdadm.read"
	// ScopeF2fsRead allows the read-only f2fs inventory (M7 first
	// checkpoint): observed f2fs mounts and dump.f2fs binary presence, with
	// no writes, no broker ops, and no dump.f2fs execution. Implied by nothing, including storage.read.
	ScopeF2fsRead = "f2fs.read"
	// ScopeXFSRead allows the read-only XFS inventory (M7 first
	// checkpoint): observed xfs mounts and xfs_info binary presence, with
	// no writes, no broker ops, and no xfs_info execution. Implied by nothing, including storage.read.
	ScopeXFSRead = "xfs.read"
	// M11 read-only networking (ADR 0008 Amendment 9, Proposed). None implies
	// another or is implied by any scope.
	//
	// ScopeNetworkingPortsRead allows the host port-use map (listening
	// sockets with owning account, process, unit and container).
	ScopeNetworkingPortsRead = "networking.ports.read"
	// ScopeNetworkingBondsRead allows the kernel bonding / LACP inventory.
	ScopeNetworkingBondsRead = "networking.bonds.read"
	// ScopeNetworkingFirewallRead allows the active firewall backend and its
	// saved configuration. It grants no firewall change.
	ScopeNetworkingFirewallRead = "networking.firewall.read"
	// ScopeDockerRead allows the M12-1 read-only Docker views (endpoints,
	// inventory, onboarding detect) through hc-docker-probe. It grants no
	// Docker change and is not a default scope.
	ScopeDockerRead = "docker.read"
	// M12-2 Compose writes (ADR 0017 item 4). None is a default scope or
	// implied by another; each is checked in hc-api and again in the broker.
	//
	// ScopeDockerOperate allows the lifecycle of HomeControl-owned and
	// adopted projects: up, down (never with volumes), restart, stop, start,
	// pull and recreate of one service.
	ScopeDockerOperate = "docker.operate"
	// ScopeDockerConfigure allows onboarding and presets, adoption, the YAML/ENV editor (read, save,
	// reveal of one .env value after step-up).
	ScopeDockerConfigure = "docker.configure"
	// ScopeDockerDestroy allows down --volumes (named volumes are deleted)
	// after step-up and a typed confirmation.
	ScopeDockerDestroy = "docker.destroy"
)

// KnownScopes lists every scope the server understands. Unknown scopes in the
// users file are rejected at load time so typos cannot silently grant nothing
// (or, in later milestones, the wrong thing). All M1 scopes are read-only.
var KnownScopes = map[string]bool{
	ScopeNetworkingProxyRead:    true,
	ScopeNetworkingProxyApply:   true,
	ScopeComposeRead:            true,
	ScopePlatformsRead:          true,
	ScopePodmanRead:             true,
	ScopeKubernetesRead:         true,
	ScopeStorageRead:            true,
	ScopeStorageProbe:           true,
	ScopeStoragePartition:       true,
	ScopeStorageReplace:         true,
	ScopeStorageMount:           true,
	ScopeStorageLVM:             true,
	ScopeSystemRead:             true,
	ScopeServicesRead:           true,
	ScopeHardwareRead:           true,
	ScopeServicesLogs:           true,
	ScopeAuditRead:              true,
	ScopeServicesOperate:        true,
	ScopeServicesConfigure:      true,
	ScopeServicesFiles:          true,
	ScopeServicesSystemctl:      true,
	ScopeHostSettingsPreview:    true,
	ScopeHostSettingsApply:      true,
	ScopeLayoutManage:           true,
	ScopeFilesRead:              true,
	ScopeFilesWrite:             true,
	ScopeFilesDestroy:           true,
	ScopePackagesRead:           true,
	ScopePackagesConfigure:      true,
	ScopeMergerFSRead:           true,
	ScopeMergerFSConfigure:      true,
	ScopeMergerFSMaintain:       true,
	ScopeZFSRead:                true,
	ScopeLVMRead:                true,
	ScopeBtrfsRead:              true,
	ScopeExt4Read:               true,
	ScopeExt4Format:             true,
	ScopeMdadmRead:              true,
	ScopeF2fsRead:               true,
	ScopeXFSRead:                true,
	ScopeNetworkingPortsRead:    true,
	ScopeNetworkingBondsRead:    true,
	ScopeNetworkingFirewallRead: true,
	ScopeDockerRead:             true,
	ScopeDockerOperate:          true,
	ScopeDockerConfigure:        true,
	ScopeDockerDestroy:          true,
}

// User is a signed-in account and its scopes. Since ADR 0018 accounts are
// system accounts: an administrator (sudo group) holds every scope.
type User struct {
	Username string
	Scopes   []string
}

// Refusal reasons from Accounts.Authenticate that the handlers treat apart
// from a wrong password. ReasonUnavailable means the broker could not be
// reached or could not answer: not counted, 503. ReasonLimited (the broker's
// own limits) is an ordinary counted refusal: only administrator names reach
// those limits, so a distinct answer would tell them apart (review 3).
// ReasonExpired comes only after a correct password.
const (
	ReasonUnavailable = "unavailable"
	ReasonLimited     = "rate-limited"
	ReasonExpired     = "expired"
)

// NotChecked reports whether a refusal reason means the password was never
// checked because the broker was unreachable, busy or timed out.
func NotChecked(reason string) bool { return reason == ReasonUnavailable }

// Accounts verifies passwords and re-checks accounts. Production uses system
// accounts through the broker (api.SystemAccounts); tests use authtest.
type Accounts interface {
	// Authenticate checks a password for login or step-up. reason is a
	// refusal class for the audit log ("" when ok), one of the Reason
	// constants or another class that the person sees as a wrong password.
	Authenticate(ctx context.Context, username, password string) (u User, reason string, ok bool)
	// Lookup re-checks that a session's account may still administer the
	// host and returns its current scopes.
	Lookup(username string) (User, bool)
}

// ValidateUsername applies the system account name policy.
func ValidateUsername(name string) error {
	if !sysaccount.ValidName(name) {
		return fmt.Errorf("invalid username %q", name)
	}
	return nil
}

// AllScopes is every known scope, sorted: what an administrator holds.
func AllScopes() []string {
	out := make([]string, 0, len(KnownScopes))
	for s := range KnownScopes {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}
