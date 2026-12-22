<!-- SPDX-FileCopyrightText: 2026 The Homelab Control Authors -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# C-4 reconciliation | S1 storage helper packaging

The Debian recipe stages the helper and marker and leaves socket enablement to the administrator.
The socket can be enabled at boot. The package scripts do not explicitly drain it on removal.

**Scope, 2026-12-22.** Compared the [C-4 plan](quartermaster-C-4.md) at
`16cdf73126cadd6a667687602cf2c3d0940619c6` with KRDucky's S1
`efd8e0cfba7cf9e6d6a074a9564bbf41e1026af8`, parent
`bc983925bb7be422a2ac36f99bf08d92827dc03a`. All paths below refer to that S1 snapshot.
The live `feat/storage-s1-write-helper` tip had moved to `17df0d49`. This note does not cover it.
ADR 0019 remains proposed. S1 covers GPT and ext4 only.

## Claims in docs/storage/COUNCIL.md, lines 67–71

| Claim | Finding | Source evidence |
| --- | --- | --- |
| Unit and socket match the stated prefix | Confirmed | `packaging/common/homelab-control-storage-apply@.service` and `packaging/common/homelab-control-storage-apply.socket` |
| Marker matches that prefix | Contradicted | The marker exists as `packaging/common/storage-apply.enabled`, outside the stated glob. |
| Debian installs helper, units and marker | Confirmed | `packaging/debian/build-deb.sh:28,61–63,79,124–125` stages the executable (0755), units (0644) and marker (0640 conffile). Postinst assigns the marker group homelab-control if present. |
| Package leaves socket disabled on fresh install | Confirmed | No apply socket enable/start in `packaging/debian/build-deb.sh`. The socket's [Install] permits later enablement. Existing local choices require separate upgrade tests. |
| Release wiring | Confirmed | `Makefile:59,69` builds and hashes the binary. `scripts/package-inventory.sh:30` allows the payload. `scripts/release-bundle.sh:120` and `scripts/release-tool.py:46` include the binary. `packaging/release/RELEASE-NOTES.template.md:34,47` lists it. |
| CI artifact wiring | Confirmed | `.github/workflows/ci.yml:84–101` lists `build/hc-storage-apply` for upload. This establishes binary inclusion in the workflow only. |
| Install assertions | Confirmed | `tests/packaging/install-test.sh:78–79` checks executable, marker existence and disabled socket. It does not establish inactivity, effective confinement or upgrade behavior. |
| Dedicated apply or replacement AppArmor profile | Not present | Neither has a profile in `packaging/debian/apparmor/`, a profile drop-in in `packaging/debian/` or an assignment in the respective `packaging/common/homelab-control-storage-{apply,replace}@.service` templates. The reported absence is confirmed. |
| CLAUDE.md explicitly makes unit sandbox failure the trigger | Contradicted | `CLAUDE.md:53` and `docs/project/07-DISTRO-PACKAGING.md:15` refer to showing the existing probe profile is insufficient on Debian or Ubuntu. The unit sandbox wording is in `docs/adr/0019-storage-write-helper.md:47–48`. Clarify the evidence standard before adding a profile. |
| Mount visibility, fstab and eject deferred | Confirmed | `docs/storage/COMPLETION-MATRIX.md:290,293` schedules mounts and fstab for S4 and eject for S6. `docs/adr/0019-storage-write-helper.md:38–48,90,96` defers access for later kinds. |

## Differences from the plan

**Activation.** Both common units check the marker. The root-only 0600 socket retains Accept=yes
and RemoveOnStop=yes. S1 ships the marker and provides WantedBy=sockets.target where C-4
proposed administrator creation and no [Install] on either unit. Clarify that ADR §1's no-[Install]
rule applies to the service only if boot enablement is intended. The root oneshot still refuses manual
start, uses a fixed executable and socket I/O, and logs errors to the journal. MaxConnections rises
from one to four. The service describes a shared write lock in a preserved 0700 runtime directory.
Prove concurrent reviews cannot admit overlapping writes or defeat locks across restarts.

**Device access.** The service keeps PrivateDevices=no and DevicePolicy=closed. Its narrower rules
match the revised ADR §1. Do not expand to the plan's future ceiling for GPT and ext4.

| DeviceAllow | S1 | C-4 future ceiling |
| --- | --- | --- |
| block-sd, block-blkext, block-virtblk | rw each | rw each |
| block-device-mapper | r | rw |
| block-md, /dev/zfs, /dev/mapper/control | No explicit grants | rw each |

**Hardening.** Both capability sets retain only CAP_SYS_ADMIN, dropping CAP_SYS_RAWIO.
The template keeps NoNewPrivileges, strict system protection, private temporary files and network,
IP denial, UNIX/netlink only, kernel and control group protections, namespace and privilege restrictions,
native syscall filtering and EPERM. It adds ProtectHome and denies @mount alongside the planned
denials. No ReadWritePaths exceptions for host configuration exist. The whole configuration directory
is hidden. ADR §4 defers storage-protected to stack kinds. It is absent from the package and will need
a narrow read-only view then. MemoryMax remains 256M, UMask 0077 and LimitCORE zero.
TasksMax falls from 32 to 16 and TimeoutStartSec rises from 10 to 12 minutes per instance.
Measure aggregate use at four connections. No explicit KillMode override appears.

**Lifecycle gap.** `packaging/debian/build-deb.sh:163–181` has no apply-specific drain,
stop or disable step in prerm and only generic purge and daemon reload in postrm. Replacement
remains separate. Verify upgrade with each socket enabled and disabled, deleted markers,
in-flight work, removal, purge and rollback. Check that no stale listener or automatic reactivation
survives. No observed runtime failure is claimed.

## Disposable guest evidence still required

- **Confinement now.** Install the exact package on disposable Debian and Ubuntu guests with virtual
  disks. Verify socket ownership, disabled and inactive defaults, marker removal, non-root denial,
  effective device and syscall restrictions, denied unrelated writes and authorized GPT/ext4 read-back.
  Record actual AppArmor state. No dedicated profile means the plan's enforcing-profile gate is unmet.
- **Mount visibility at S4.** Check mount and unmount from outside the service namespace after exit.
- **Atomic fstab updates at S4.** Prove crash-safe replacement, recovery and preservation of unmanaged
  bytes without granting broad /etc access.
- **Eject at S6.** Verify busy-device refusal and safe unmount, close and targeted sysfs deletion
  under kernel protections. Virtual eject alone cannot establish physical power-off.

Record guest versions, SHA, package hash, commands and sanitized outcomes. This comparison used
`git show`, `git ls-tree` and `git grep` against pinned files. No build, install, make check, product
code review, guest run, host storage access, grading or release action. CI results remain unverified.
