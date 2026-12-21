<!-- SPDX-FileCopyrightText: 2026 The Homelab Control Authors -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# C-4 | Packaging plan for hc-storage-apply

Quartermaster, 2026-12-21. Design only on `docs/storage-C-4-plan`, based on main
`6b080baf539893fb1a68ea19562a50dd769f6093` (PR #234).
[ADR 0019](../../adr/0019-storage-write-helper.md) is proposed. Reconcile this plan with S1
after it lands, before changing packaging. No implementation, product review or release decision here.

## Activation and package contents

Ship alongside replacement and MergerFS. Neither existing socket grants consent for this helper.
Stage the root-owned executable at `/usr/lib/homelab-control/hc-storage-apply` (0755), the following
units under `/usr/lib/systemd/system` (0644) and the Debian profile and drop-in below.
Add these files to package inventory, provenance and removal checks.

- `homelab-control-storage-apply.socket` listens on `/run/homelab-control/storage-apply.sock`.
  Copy replacement's root:root 0600, DirectoryMode=0755, Accept=yes, MaxConnections=1 and
  RemoveOnStop=yes. Verify the parent cannot be replaced or written by untrusted users.
- `homelab-control-storage-apply@.service` requires and follows that socket. Use RefuseManualStart=yes,
  Type=oneshot, root:root, socket stdin/stdout, journal stderr and one fixed ExecStart at the path above.
  One typed request per instance. Never log passwords or raw requests.
- Both check `ConditionPathExists=/etc/homelab-control/storage-apply.enabled`. Interpret ADR §1
  conservatively as no [Install] on either unit. Replacement's socket has [Install] and a shipped
  marker. For apply, ship instructions only. The administrator creates the root-owned marker
  and explicitly starts the socket after checking exclusions. Repeat start after reboot.
  To revoke access, block new requests, drain, stop the socket and remove the marker.
  A marker change alone does not stop a running unit. Resolve any boot activation request in the ADR.

## Confinement contract

Keep the broker on PrivateDevices=yes. Use PrivateDevices=no and DevicePolicy=closed only in
the helper, with the following DeviceAllow ceiling from §1. Grant no mknod access.

| DeviceAllow target | Replacement | Apply |
| --- | --- | --- |
| block-sd, block-blkext, block-virtblk, block-md (one rule each) | rw | rw |
| block-device-mapper | r | rw |
| /dev/zfs | rw | rw |
| /dev/mapper/control | absent | rw |

Limit grants to delivered kinds. Verify effective rules with the actual drivers loaded on each guest.
Missing control nodes or unsupported classes disable the affected kind. Never fall back to all devices.
These rules cover whole classes. They cannot distinguish an empty target from the system disk.
Require fresh by-id identity, signatures, holders, mount and stack checks, system and protected-list
exclusions, digest match, closed argv and read-back. Refuse missing or unreadable protection policy.
The broker must enforce scopes, plan token, sudo step-up, destructive serial confirmation and durable
device and stack locks shared with replacement. An interrupted intent keeps its locks until reviewed.
Never retry an uncertain write automatically.

Carry over replacement's bounding and ambient sets (only CAP_SYS_ADMIN and CAP_SYS_RAWIO),
NoNewPrivileges, PrivateTmp, PrivateNetwork, IPAddressDeny=any, AF_UNIX/AF_NETLINK only,
ProtectKernelTunables/Modules/Logs, ProtectControlGroups/Clock/Hostname, RestrictNamespaces,
RestrictRealtime, RestrictSUIDSGID, LockPersonality, MemoryDenyWriteExecute and native syscall ABI.
Use @system-service with explicit @mount for approved mount actions. Retain EPERM for @swap,
@reboot, @module, @obsolete, @debug, @cpu-emulation and @clock. Verify effective filters.
Start with UMask=0077, LimitCORE=0, MemoryMax=256M, TasksMax=32 and TimeoutStartSec=10min.
Measure before adjusting. Prefer control-group cleanup. Replacement's KillMode=process serves a
specific background copy. Require separate lifecycle evidence before allowing surviving children.

Use ProtectSystem=strict to bound writes beyond replacement's full setting. Limit ReadWritePaths
to /etc/fstab, /etc/lvm/archive, /etc/lvm/backup, /etc/zfs, /etc/mdadm and /run, only as needed.
Keep state, audit data and credentials inaccessible. Replacement hides all of /etc/homelab-control.
Instead expose only storage-protected read-only via a restricted view and verify sibling denial.
Keep these actions unavailable until proven in installed guests:

- Mount success must be visible in the host namespace after the instance exits. A private mount
  namespace can hide the change. Verify independently outside the helper.
- A file-only fstab grant may prevent atomic rename. Prove crash-safe updates of marked
  `# homelab-control:<id>` lines while preserving unmanaged bytes. Never grant all of /etc.
  Use the ADR's native tools for LVM backups and marked mdadm additions.
- Eject's sysfs delete conflicts with protected kernel tunables. Seek a reviewed narrow design
  before enabling it. Do not relax global protections.

## Debian and Ubuntu AppArmor

There is no dedicated replacement profile or profile assignment in this base package despite
ADR §1's analogy. Follow the MergerFS packaging layout. The existing probe denies mount and
must remain read-only. Record Debian or Ubuntu evidence of insufficiency before adding a profile,
as required by [owner policy](../../project/07-DISTRO-PACKAGING.md), or obtain explicit clarification.

Propose `/etc/apparmor.d/usr.lib.homelab-control.hc-storage-apply` in enforce mode and
`homelab-control-storage-apply@.service.d/apparmor.conf` with mandatory
`AppArmorProfile=hc-storage-apply`. Allow only the two capabilities above, necessary libraries,
probe metadata, resolved device nodes and the specific writable files and runtime locks needed.
Use exact trusted executable paths with inherited confinement (ix) for probes and S1's sfdisk and
mkfs.ext4 once delivered. Add further ADR §3 tools and narrowly scoped mount rules per reviewed kind.
Deny shells, arbitrary executables, IP networking, ptrace and unrelated writes. Restrict netlink
to proven probe needs. Require a verified enforcing profile before accepting requests, including
after reboot. A disabled AppArmor subsystem needs an explicit readiness check beyond the drop-in.

## Package transitions

1. **Fresh install and postinst configure.** Ship empty `/etc/homelab-control/storage-protected`
   as a root-owned 0640 conffile and register the profile as a conffile. Preserve local edits and
   deletions. Never truncate an existing list. Reload systemd on live systems. Load or replace
   the profile with apparmor_parser and verify enforcement. On failure keep apply unavailable,
   report why and prevent stale policy reuse. Offline installs defer verification until activation.
   Never enable, start or exercise storage writes from maintainer scripts.
2. **Upgrade.** Preserve replacement's binary, profile state if locally provided, marker presence
   or deletion, enablement and socket choice. Leave MergerFS untouched. Never copy consent.
   Before changing binaries, quiesce new work and defer upgrade if operations cannot safely drain.
   Preserve journal and locks. On later apply upgrades retain administrator configuration, reload
   policy and require a fresh plan before writes. Coordinate broker and helper versions. Reject
   mismatches. Retire the old GPT, ext4 and read-back templates only with their delivered replacements.
   No fallback to privileged broker execution.
3. **Removal and purge.** In prerm prevent new work and drain before stopping the socket and
   instances. Defer on active writes. In postrm unload only the unused apply profile on final
   removal, reload systemd when available and skip teardown on upgrade or failed upgrade.
   Retain conffiles on remove. On purge let dpkg handle package conffiles, warn to back up
   exclusions and preserve administrator-owned files, journal, audit and storage configuration.
   Never unmount or undo disk operations. Require renewed consent on reinstall even with a stale marker.
4. **Rollback.** Keep apply stopped, reconcile pending intents and verify journal compatibility
   before restoring a matching earlier broker/package pair. Block incompatible downgrade.
   Package rollback cannot reverse a disk write.

## Evidence and next gate

`git status -sb` and `git rev-parse HEAD` confirmed the clean starting branch and SHA above.
`git grep -n storage-replace -- packaging` and inspection of `packaging/common/` and
`packaging/debian/build-deb.sh` (lines 38–45, 57–59, 75, 117–119, 133–140, 156–175)
show the marker, profile reload list and lack of replacement-specific removal handling.
No make check, Graphify code review, build, install, VM or disk tests in this plan-only assignment.

After S1, require independent high-risk review, matching Graphify index, guard tests and package
inventory checks. Run systemd-analyze verify and profile parsing, then install the actual package
on disposable Debian stable, Ubuntu LTS and supported Ubuntu .10 guests with virtual disks only.
Exercise fresh install, upgrade with replacement on/off and marker deleted, reboot, removal, purge
and rollback. Verify non-root socket denial, missing marker/profile, malformed policy, forbidden
tools/devices, concurrent replacement, interrupted upgrade, stale digest and successful authorized
read-back. Record exact guest versions, source SHA, package hash, effective confinement, commands,
sanitized denials, observed state and resource peaks. No host disks or tank pool. Production
activation and release acceptance remain owner decisions.
