# Storage Completion Matrix

Living record for the Storage Completion Directive (owner, 2026-12-21; `docs/m2/OWNER-DECISIONS.md`).
Every row is checked against source, not plans. A row is never removed to make the matrix pass.

**Baseline:** `origin/main` `bbb55b27` (2026-12-21). Branch `feat/storage-completion`.
**Authorization:** storage writes authorized for implementation and VM testing, gated by the sudo password
step-up (ADR 0018) and ADR 0011. Production activation and stable release: owner acceptance.

## Verdicts

- **Missing**: no code.
- **Partial**: some of the requirement exists.
- **Not integrated**: code exists but no route, broker op or UI reaches it.
- **Not validated**: integrated, but there is no installed-build VM evidence on Debian 13 and Ubuntu 26.04.
- **Validated**: VM evidence on both, not yet owner-accepted.
- **Blocked**: cannot proceed. The blocker is named.
- **Ready**: ready for owner acceptance.
- **Unsupported (native)**: the native tool cannot do it. This is not unfinished work.

Columns: **Where** (backend / API / UI), **Auth** (R = read-only authorized; W = write, sudo step-up),
**Tests** (unit / VM), **Design** (HCIS spec, Figma), **Verdict**. "—" = none.

## Cross-cutting findings (baseline)

1. **Writes cannot reach disks in an installed build.** `storage.partition.apply` and `ext4.format.apply`
   run in the main broker, which is `PrivateDevices=yes`. Only `hc-storage-replace` and
   `hc-mergerfs-apply` have their own helper units. A confined storage write helper is the critical path
   for every write row below.
2. **Disconnected code:** `internal/capacity` (PR #223) has no route, op or UI. Partition apply, ext4 format
   and file permissions have API routes but no UI.
3. **Write locks are in broker memory only.** They are released on restart; the journal survives. Review
   before multi-stage operations (replacement roadmap, expansion).
4. **HCIS storage components are specs only.** CapacityBar, DriveBayGrid, StorageOverview, StoragePools,
   DependencyGraph, OperationPreview, ConfirmDialog, RiskBadge, FileBrowser, PathPicker and
   BackgroundJobPanel are "Proposed" in `docs/ui/hcis/components/`. None is in `frontend/app`.
5. **Stale labels:** module descriptions in `backend/internal/modules/modules.go` still say "read-only"
   for mergerfs/zfs; `Storage.tsx` says nothing is changed while offering replacement; the `Files.tsx`
   header comment says read-only; deleting a chassis has no confirmation.
6. **Browser e2e and accessibility:** `tests/e2e/{storage,layout,files}_browser.py` exist but run in no CI
   or make target. No storage vitest runs axe.
7. **Figma:** the file `zen0xLOjYECWvXG0Y5QhtN` (one page) has frames for Storage (`1:232`), Locate and map a
   drive, Replace a storage drive, Design your storage, Compare compatible layouts, Configure storage
   layers, and Docker storage-aware provisioning. All other storage screens have no design.
8. **Tooling:** Figma MCP is signed in. UXKIN works, but its library is mostly iOS and web references, so
   it is of limited use for dense admin screens. Council agents are not reachable (see `COUNCIL.md`).

## 3. Storage overview

| Requirement | Where | Auth | Tests | Design | Verdict |
|---|---|---|---|---|---|
| Physical / allocated / available capacity, utilization | storageinfo graph; `GET /storage`; Storage.tsx, Dashboard card | R | unit / M5 | StorageOverview spec; Figma 1:232 | Partial (no unified totals) |
| Pools, arrays, VGs, LVs, datasets, subvolumes summary | per-tech pages | R | unit / M7 | StoragePools spec | Partial (no unified overview) |
| External storage, SSD caches, health, maintenance, degraded, warnings | — | R | — | — | Missing |
| Capacity trends | snapshots exist (state) | R | — | — | Missing |
| Application dependencies | — | R | — | DependencyGraph spec | Missing |
| Navigate summary → resource | — | — | — | — | Missing |
| Observed / estimated / unavailable / unsupported labels | storageinfo evidence+confidence | R | unit | — | Partial |

## 4. Physical disks

| Requirement | Where | Auth | Tests | Design | Verdict |
|---|---|---|---|---|---|
| Discovery: SATA/SAS/NVMe/USB/virtual | storageinfo, hwinfo, `storage.probe` (lsblk) | R | unit / M5 VM | Figma 1:232 | Validated (virtual only) |
| Stable identity (WWN/EUI/serial, by-id) | storagecap/identity.go (PR #232 open) | R | unit | — | Partial (PR #232 not merged) |
| Model, serial, firmware, capacity, sectors, rotational, transport | storageinfo, probe | R | unit / M5 | — | Validated |
| Negotiated link speed | — | R | — | — | Missing |
| Temperature, power-on hours, SMART health, wear, errors | probe smartctl | R | unit / M5 | — | Validated (virtual disks report little) |
| FS / RAID / pool / LVM membership, mount status | graph edges | R | unit / M7 | — | Partial |
| Physical location | layout (manual) | R+W app DB | unit / e2e script | DriveBayGrid spec | Partial |

## 5. HBA and enclosures

| Requirement | Where | Auth | Tests | Design | Verdict |
|---|---|---|---|---|---|
| HBA/controller inventory, port/PHY, attached drives | storageinfo/hardware.go | R | unit | — | Partial (no UI topology) |
| SES enclosure discovery and slots | hardware.go (ses sysfs) | R | unit | — | Partial (no hardware evidence) |
| Configurable layouts, rows/cols, numbering, orientation | state/layout.go; DriveBays.tsx | W app DB | unit, e2e script | DriveBayGrid spec | Validated Stage A (accepted 2026-11-20) |
| Manual assignment, import/export | same | W app DB | unit | — | Validated |
| Location history | — | — | — | — | Missing |
| Locate LED on / timeout / off | — | W | — | — | Missing; hardware evidence needed (VMs have no SES) |
| Verified / inferred / unknown location | layout provenance | R | unit | — | Partial |
| HBA Viewer concept reuse (MIT) | D-12 | — | — | — | Partial |

## 6. SMART

| Requirement | Where | Auth | Tests | Design | Verdict |
|---|---|---|---|---|---|
| SATA/SAS/NVMe health, temp, reallocated/pending/uncorrectable, NVMe wear | probe smartctl | R | unit / M5 | — | Validated (fixed attribute set) |
| Error history, full attribute table | — | R | — | — | Missing |
| Short/extended self-tests, progress, history | — | W | — | — | Missing |
| Trends | — | R | — | — | Missing |
| No HDD wake (`--nocheck=standby`) | probe | R | unit | — | Validated |
| Adaptive configurable polling | fixed 60 s UI poll | R | — | — | Missing |
| Missing SMART ≠ healthy | probe/UI | R | unit | — | Partial |

## 7. Partitions

| Requirement | Where | Auth | Tests | Design | Verdict |
|---|---|---|---|---|---|
| GPT inspection | partplan readback (sfdisk --json) | R | unit | — | Partial (dry-run static only) |
| MBR inspection | refused | R | — | — | Missing |
| Create/delete/resize/align/label/type | partplan dry run; `storage.partition.*` through hc-storage-apply (whole-disk GPT write); Storage page review → label serial → sudo password → write (S2) | W | unit, Vitest, VM API + browser | — | Partial: whole-disk GPT create only; delete/resize/label/type editing missing |
| Free-space visualization | PartitionPlan.tsx SVG bar | R | unit | — | Partial |
| Protection: mounted, members, system devices, overlap | partplan, storagecap | W | unit | — | Partial |
| Table initialization (never automatic) | apply op | W | unit | — | Partial |

## 8. Filesystems

| Requirement | Where | Auth | Tests | Design | Verdict |
|---|---|---|---|---|---|
| Discovery ext4/XFS/Btrfs/ZFS/F2FS | *info packages | R | unit / M7 | — | Validated |
| Discovery NTFS/exFAT/FAT/ISO9660/UDF | mountinfo only | R | — | — | Partial |
| mkfs ext4 | `ext4.format.*` through hc-storage-apply; Storage page format of a probed disk or partition (S2) | W | unit, Vitest, VM API + browser | — | Implemented (S2); VM evidence in PR |
| mkfs other types | XFS and single-device Btrfs: `fs.mkfs.xfs`, `fs.mkfs.btrfs` through `ext4.format.*` with a filesystem field; format panel choice (S4, branch feat/storage-s4-mkfs) | W | unit, Vitest, VM API (Debian 13 + Ubuntu 26.04.1, after reboot; FS-EVIDENCE-961e50cf.md) | — | Validated (XFS, single-device Btrfs); f2fs, exFAT, vfat, NTFS Missing |
| Mount/unmount, temporary/persistent, read-only, options, fstab | ext4 persistent mount/unmount: `fs.mount.ext4`/`fs.unmount` through hc-storage-apply (one marked fstab line by UUID, nofail, optional ro), `storage.mount.*` broker ops, Storage page Mount panel (S4, PR #240); XFS and single-device Btrfs read from the superblock, fsck pass 0 (S4, feat/storage-s4-mkfs) | W | unit, Vitest, VM API | — | Validated (ext4, XFS, single-device Btrfs persistent; temporary mounts, multi-device Btrfs and custom options Missing) |
| Label, UUID | read | R | unit | — | Partial |
| Check/repair/resize | — | W | — | — | Missing |
| Software Center install offers | InstallPlanDialog | — | unit | — | Validated |

## 9–10. Adaptive designer and mixed capacity

| Requirement | Where | Auth | Tests | Design | Verdict |
|---|---|---|---|---|---|
| Capacity engine: ZFS, md, Btrfs, LVM linear, mergerfs, SnapRAID; caches; tiers; staged upgrades | internal/capacity | R | unit | Figma 6:2, 6:64, 6:110 | Not integrated |
| LVM2 RAID1/4/5/6/10 capacity (extent-based) | internal/capacity CalculateLVM (PR #238) | R | unit, real-VM vectors | — | Partial (RAID1/5/6/10; RAID4 Missing) |
| Wizard (workload, drives, compare, override, recommendation) | — | R | — | Figma 6:2/6:64 | Missing |
| Mixed-capacity explanation, progressive upgrade roadmap | capacity Simulate | R | unit | — | Not integrated |
| Apply chosen design | — | W | — | Figma 6:110 | Missing |

## 11. ZFS

| Requirement | Where | Auth | Tests | Design | Verdict |
|---|---|---|---|---|---|
| Pool/vdev/dataset discovery, health, scrub status | `zfs.status`; ZFS.tsx | R | unit / M7 (Ubuntu) | — | Validated (Ubuntu; Debian has no ZFS by default) |
| Create pool (mirror/RAIDZ1-3/dRAID), import/export | — | W | — | — | Missing |
| Datasets, zvols, snapshots, clones, properties | — | W | — | — | Missing |
| Scrub start/stop | — | W | — | — | Missing |
| Replace | hc-storage-replace | W | unit / M9 VM | Figma 5:84 | Validated (not accepted) |
| Expansion (add vdev, RAIDZ expansion if supported, autoexpand) | — | W | — | — | Missing |
| L2ARC, SLOG, special vdev, spares | capacity model only | W | unit | — | Missing (apply) |
| Encryption capability | — | R | — | — | Missing |

## 12–13. Native LVM2 RAID and caching

| Requirement | Where | Auth | Tests | Design | Verdict |
|---|---|---|---|---|---|
| PV/VG/LV discovery incl. RAID images/meta, sync, cache, thin | `lvm.status`; LVM.tsx; Storage.tsx LVM tables | R | unit / M7 | — | Validated |
| PV create, VG create/extend | `lvm.raid.create` through hc-storage-apply; `storage.lvm.create.*`; Storage page LVM panel (S3, PR #241): pvcreate, vgcreate (tagged), vgextend for the cache disk | W | unit, Vitest, VM API | — | Partial (create only, as part of an LV create; extending an existing VG Missing) |
| LV linear/striped/RAID0/1/4/5/6/10 create | `lvm.raid.create` through hc-storage-apply; `storage.lvm.create.*`; Storage page LVM panel (S3, PR #241): raid1, raid5, raid6, raid10 | W | unit, Vitest, VM API | — | Validated: raid1, raid5, raid6, raid10. Missing: linear, striped, raid0, raid4 |
| Extent-accurate allocatable capacity per layout | internal/capacity CalculateLVM (PR #238), used by the S3 plan | R | unit, real-VM vectors, VM API (1530 extents exact) | — | Validated (RAID profiles) |
| Sync, scrub (check/repair), repair, replace, pvmove | — | W | — | — | Missing |
| Reshape/convert (lvconvert) | — | W | — | — | Missing |
| Thin pools, thin LVs, snapshots, metadata | read only | W | — | — | Missing (write) |
| dm-cache / cachevol / cachepool, writethrough/writeback, attach/flush/detach | `lvm.raid.create` through hc-storage-apply; `storage.lvm.create.*`; Storage page LVM panel (S3, PR #241): cachevol attach at create, writethrough or writeback | W | unit, Vitest, VM API | — | Partial (attach at create Validated; cachepool, flush, detach Missing) |
| dm-writecache | read only | W | — | — | Missing (write) |
| **Reference: LVM RAID6 + SSD cache, VM-tested** | S3, PR #241; evidence LVM-EVIDENCE-c3aac854.md | W | VM API, Debian 13.8 + Ubuntu 26.04.1, after reboot | — | Validated (format and mount of the LV not assigned: council 2026-12-22) |
| Metadata backup/restore (vgcfgbackup) | — | W | — | — | Missing |

## 14. mdadm

| Requirement | Where | Auth | Tests | Design | Verdict |
|---|---|---|---|---|---|
| Discovery, members, degraded, rebuild progress | `mdadm.status`; Mdadm.tsx | R | unit / M7 | — | Validated |
| Create, assemble, spares, check/repair, grow, reshape, bitmap | — | W | — | — | Missing |
| Replace (add/remove/replace) | hc-storage-replace | W | unit / M9 VM | — | Validated (not accepted) |

## 15. Btrfs

| Requirement | Where | Auth | Tests | Design | Verdict |
|---|---|---|---|---|---|
| Discovery, profiles, device stats, scrub status, subvolumes | `btrfs.status`; Btrfs.tsx | R | unit / M7 | — | Validated |
| mkfs (single/multi, profiles), device add/remove, balance, scrub, resize | — | W | — | — | Missing |
| Subvolumes, snapshots, quotas, compression | — | W | — | — | Missing |
| Replace | hc-storage-replace | W | unit / M9 VM | — | Validated (not accepted) |
| RAID5/6 warnings (not offered as default) | read | R | unit | — | Partial |

## 16. MergerFS and SnapRAID

| Requirement | Where | Auth | Tests | Design | Verdict |
|---|---|---|---|---|---|
| Branch discovery, capacity, policies (read) | mergerfsinfo; MergerFS.tsx | R | unit / M8 | — | Validated |
| Pool mount/persist, create policy, minfreespace | hc-mergerfs-apply; MergerFSActions.tsx | W | unit / M8 (Ubuntu 24.04 only) | — | Not validated (Debian 13/Ubuntu 26.04) |
| Branch add/remove/migration planning | — | W | — | — | Missing |
| SnapRAID status, sync, scrub, filtered fix | helper | W | unit / M8 | — | Validated |
| Parity levels, content files, config validation | persist writes conf | W | unit | — | Partial |
| Scheduled maintenance | — | W | — | — | Missing |
| Parity capacity vs data drives | capacity (not integrated) | R | unit | — | Not integrated |
| SnapRAID drive replacement / recovery planning | — | W | — | — | Missing |

## 17–19. Replacement, expansion, migration

| Requirement | Where | Auth | Tests | Design | Verdict |
|---|---|---|---|---|---|
| Replacement ZFS/md/Btrfs: plan, review, typed serial, step-up, rebuild monitor | replaceplan, replaceexec, hc-storage-replace; DriveSwap/ReplacePlan | W | unit / M9 VM | Figma 5:84 | Validated (not accepted) |
| Replacement: LVM RAID, SnapRAID, MergerFS migration, SSD cache | — | W | — | — | Missing |
| Concurrent-replacement refusal, redundancy restored first | locks (memory) | W | unit | — | Partial (finding 3) |
| Expansion: add drives, replace smaller, reshape, VG/LV/thin/cache/fs growth | — | W | — | — | Missing |
| Persistent staged roadmap | capacity Simulate (not persisted) | W | unit | — | Missing |
| Migration: pvmove, datasets, fs, cache attach/detach, evacuation, retirement | — | W | — | — | Missing |

## 20. Storage-aware application provisioning

| Requirement | Where | Auth | Tests | Design | Verdict |
|---|---|---|---|---|---|
| Workload profiles and recommendations for Docker volumes | — | R | — | Figma 7:2 | Missing (coordinate with Docker module) |

## 21. External storage

| Requirement | Where | Auth | Tests | Design | Verdict |
|---|---|---|---|---|---|
| USB/removable discovery | hwinfo | R | unit | — | Partial |
| Mount (temp/persistent/read-only), browse, capacity | — | W | — | — | Missing |
| Busy diagnostics, safe unmount, LUKS close, eject, power-off | — | W | — | — | Missing; power-off needs hardware evidence |
| Backup profiles, backup-and-eject | — | W | — | — | Missing |

## 22–23. File manager and bulk renamer

| Requirement | Where | Auth | Tests | Design | Verdict |
|---|---|---|---|---|---|
| Browse, roots, content view/edit, download, upload (8 MiB), create, rename (same root), delete (non-recursive) | filesinfo; Files.tsx | W (dev authorized) | unit / e2e script | FileBrowser spec | Partial; Not validated |
| Ownership/permissions | hc-files-perms; no Files UI | W | unit | PermissionEditor spec | Not integrated |
| Dual pane, copy, cross-root move with verify, search, archives, checksums, compare, sync, favorites | — | W | — | — | Missing |
| Background transfers, progress, cancel, retry, conflicts | — | W | — | BackgroundJobPanel spec | Missing |
| Bulk rename: rules, regex, fuzzy, preview, conflicts, history, undo | — | W | — | — | Missing |

## 24. Backup and restore

| Requirement | Where | Auth | Tests | Design | Verdict |
|---|---|---|---|---|---|
| Profiles, destinations, incremental, archives, schedule, verify, restore, history | — | W | — | — | Missing |

## 25. Mounts, shares, remote storage

| Requirement | Where | Auth | Tests | Design | Verdict |
|---|---|---|---|---|---|
| Local mount management | ext4 persistent mounts (S4, PR #240); see section on filesystems | W | unit, Vitest, VM API | — | Partial |
| SMB/NFS shares, CIFS/NFS remote mounts | — (docs/addons plan) | W | — | ShareList spec | Missing (coordinate with File Services addon) |

## 26. Unified topology

| Requirement | Where | Auth | Tests | Design | Verdict |
|---|---|---|---|---|---|
| Graph: drives, controllers, partitions, md, PV/VG/LV, mounts | storageinfo graph | R | unit | DependencyGraph spec | Partial |
| ZFS, Btrfs, cache, thin, shares, containers, apps, backups in graph | — | R | — | — | Missing |
| Used for impact analysis (replace, eject, remove) | replaceplan locate (partial) | R | unit | — | Partial |
| Topology view | relationships table only | R | unit | — | Partial |

## 27. Storage WebUI workspaces

| Workspace | Today | Figma | Verdict |
|---|---|---|---|
| Overview | Storage.tsx inventory | 1:232 | Partial |
| Disks, SMART, HBA/enclosures | Storage.tsx sections | 1:232, 5:2 | Partial |
| Partitions | PartitionPlan (dry run) | — | Partial |
| Filesystems, mounts | ext4/XFS/f2fs read pages | — | Partial |
| ZFS, LVM2, mdadm, Btrfs | read pages | — | Partial |
| MergerFS, SnapRAID | read and actions | — | Partial |
| SSD caching, thin provisioning, snapshots | read tables | — | Partial |
| Replacement | DriveSwap, ReplacePlan | 5:84 | Partial |
| Expansion, migration, designer | — | 6:2, 6:64, 6:110 | Missing |
| External storage, backup and restore | — | — | Missing |
| File manager, advanced rename | Files.tsx single pane | — | Partial |
| Topology, operations, history | OperationsJournal.tsx (generic) | — | Partial |

## 28–37. Quality gates (current branch)

| Gate | State |
|---|---|
| make check | baseline green on main |
| Frontend typecheck, build | part of make check (`tsc -b`, `vite build`) |
| Browser e2e storage | scripts exist, not run in CI |
| Accessibility (axe) on storage | none in vitest; scripts only |
| Graphify | not yet run on this branch |
| VM matrix (section 32) | read-only rows done; write rows none |
| Independent review | none yet |
| Performance baseline | core memory measured (PR #227); storage not measured |
| Release candidate | none |

## Critical path and batches

1. **S1 – Storage write foundation.** A confined storage write helper unit with device access, a closed
   argv grammar and the storagecap phase machine. Move `partition.apply` and `ext4.format.apply` onto it,
   persist write locks, and give the UI the sudo step-up. Every other write depends on this.
   *Status 2026-12-22:* helper, broker move, packaging and guards done on `feat/storage-s1-write-helper`
   (ADR 0019). Persisted locks are deferred to the long-running stack kinds (ADR 0019 section 7, C-3-5).
   The UI step-up and the partition and format UI move to S2. New S2 item: refuse a disk whose serial or
   WWN another disk also reports.
   *S2 status:* partition and format UI with the sudo prompt, and the helper's identity read-back and
   shared-identity refusal, are on `feat/storage-s2-wire`. Capacity designer, overview, file permissions
   UI and the label fixes are next.
2. **S2 – Wire what exists.** Capacity engine → API → designer and comparison UI (plus LVM RAID profiles);
   partition and format UI; file permissions UI; unified overview with honest labels; fix stale labels and
   add the chassis-delete confirmation.
3. **S3 – LVM2.** PV/VG/LV create and extend, RAID0–10 with extent-accurate capacity, cache and writecache,
   thin. Reference configuration: RAID6 + SSD cache, tested in VMs.
4. **S4 – Filesystems and mounts.** mkfs for each type by capability, mount/unmount, fstab with ownership
   rules, check and repair.
5. **S5 – ZFS, mdadm, Btrfs create, expand and maintain.** Scrub, snapshots and datasets.
6. **S6 – SMART self-tests, external storage, eject.**
7. **S7 – File manager.** Copy and move jobs, dual pane, archives, checksums, then the bulk renamer.
8. **S8 – Backup and restore, then migration and expansion roadmap.**
9. **S9 – Shares and remote mounts** (with the File Services addon), application provisioning, topology view.
10. **S10 – HCIS and Figma pass per workspace, e2e and axe in CI, VM matrix, performance, release
    candidate.**

Figma and UXKIN work runs inside each batch for that batch's workspaces.
