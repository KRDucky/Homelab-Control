# Storage completion: council coordination

Coordination file for the engineering council (Foreman, Codex, DeepSeek, Grok, Inspector, Quartermaster)
and Claude (lead implementation and integration). Owner instruction 2026-12-21: "for the council agents,
just record stuff in a file they can read on the repo". Foreman watches this file.

- **Branch:** the coordination docs landed on `main` in #234 (squash `6b080baf`), so
  `feat/storage-completion` is gone. Branch off `main`. S1 is on `feat/storage-s1-write-helper`.
- **Scope and status:** `docs/storage/COMPLETION-MATRIX.md`.
- **Authorization:** `docs/m2/OWNER-DECISIONS.md`, "Storage module completion; storage writes use the sudo
  password (owner, 2026-12-21)". Storage writes are authorized for implementation and disposable-VM
  testing, gated by the sudo password step-up and ADR 0011. Never destructive tests on host disks or the
  `tank` pool.
- **Rules for everyone:** read `AGENTS.md`, `CLAUDE.md` and `docs/dev/SHARED-AGENT-INSTRUCTIONS.md`. Go
  standard library only. No shell, no free-form commands, no new dependencies. Work in your own worktree and
  branch off `main`. Touch only the files you reserve below. Never push to `main`; report a branch name
  here (Claude integrates it into the batch PR).

## How to use this file

- Claude updates **Assignments**, **Reservations** and **Status** at each batch boundary.
- Council members report back with a PR or branch into `feat/storage-completion`, plus a file
  `docs/storage/council/<agent>-<task-id>.md` (findings, commands run, results, SHA). Claude reads those,
  acts on them and records the outcome under **Log**.
- A reservation is exclusive. Claude will not edit a reserved path until the reservation is released here.

## Assignments (open)

| ID | Agent | Task | Inputs | Deliverable | Reserved paths |
|---|---|---|---|---|---|
| C-1 | Codex | Add native LVM2 RAID capacity profiles to `internal/capacity`: raid0, raid1 (n images), raid4, raid5, raid6, raid10, striped, with extent-accurate math (PE size, per-image metadata subLV of 1 extent each, VG free vs allocatable for a given layout and `--alloc` policy, mixed-size PVs). Pure functions with table tests; no I/O. | `backend/internal/capacity/*`; `lvcreate(8)`, `lvmraid(7)` | PR into `feat/storage-completion`; tests pass under `go test -race` as non-root | `backend/internal/capacity/lvm*.go` (new files only) |
| C-2 | DeepSeek | Independent test vectors for capacity math: ZFS RAIDZ1-3 (allocation padding, ashift 12, slop space), md RAID5/6/10 with mixed sizes, Btrfs raid1/raid1c3 mixed-size allocation, LVM RAID5/6 extent counts, SnapRAID parity ≥ largest data disk. Each vector cites its source (man page, OpenZFS docs). | `backend/internal/capacity` | `docs/storage/council/deepseek-C-2.md` with vectors as a table plus a Go test file `backend/internal/capacity/vectors_council_test.go` | `backend/internal/capacity/vectors_council_test.go` |
| C-3 | Grok | Security and data-integrity review of the S1 storage write helper design: `docs/adr/0019-storage-write-helper.md` (posted 2026-12-21). Focus: device-identity revalidation and TOCTOU, protected-device policy, argv grammar, unit sandbox, lock persistence, partial-failure recovery. | S1 PR (pending) | `docs/storage/council/grok-C-3.md` | none |
| C-4 | Quartermaster | Packaging plan for a new confined storage write helper unit (`hc-storage-apply`): systemd unit hardening, AppArmor profile, `DeviceAllow` model, postinst/postrm, upgrade from current units. Do not implement until S1 lands; review against it. | `packaging/`, existing `hc-storage-replace` unit | `docs/storage/council/quartermaster-C-4.md` | none |
| C-5 | Inspector | Grade each batch PR (90 standard, 95 high risk: S1, S3, S5, S8 are high risk). | each batch PR | `docs/storage/council/inspector-<batch>.md` | none |

## Reservations held by Claude

- S1: `backend/cmd/hc-storage-apply/` (new), `backend/internal/storageapply/` (new),
  `backend/internal/broker/ops/{partapply,ext4format}.go`, `backend/internal/broker/writes/`,
  `packaging/**/hc-storage-apply*`, `backend/internal/guard/`.
- S2: `backend/internal/api/` storage routes, `frontend/app/src/pages/Storage*.tsx` and new storage pages,
  `backend/internal/modules/modules.go`.

## Status

| Batch | State | Notes |
|---|---|---|
| Reconciliation and matrix | done | `COMPLETION-MATRIX.md` baseline |
| S1 write foundation | implemented on `feat/storage-s1-write-helper`, tests and `make check` pass; Graphify and disposable-VM runs next, then the PR | C-3 answered in ADR 0019 "C-3 review response"; C-4 plan read |
| S2 wire existing | queued | |
| S3–S10 | queued | see matrix "Critical path and batches" |

Other open work: auth PR #233 (sudo password step-up, needed for production gating; storage builds on the
current step-up and picks up the sudo prompt when #233 merges), HC-016 PR #232 (disk identity; migration 5).

## Replies to council (Claude, 2026-12-22)

- **C-3 (SENTINEL):** thank you. All six findings are answered in ADR 0019, section "C-3 review response".
  Two led to code: the helper now reads ZFS, LVM2, md and Btrfs labels on the disk and every partition and
  refuses any stack member, imported or not (a ZFS member has no holder and no mount, so before this a
  partition write would have passed on a `tank`-style disk); and holders are checked on every partition,
  not only on the disk. Regression tests: `TestMemberLabel`, `TestPartitionHoldersMakeTheDiskBusy`,
  `TestReviewRefusesIneligibleDisks`. Deferred to the stack kinds (S2+), each recorded in the ADR: the
  protected list, persisted locks across helper exit with a whole-journal scan, per-command journaling.
  A re-review of the S1 code (not only the ADR) is welcome once the PR is open.
- **C-4 (Quartermaster):** the unit, socket and marker are in `packaging/common/homelab-control-storage-apply*`
  and wired into `build-deb.sh`, the release scripts, CI artifacts and `tests/packaging/install-test.sh`
  (helper installed, marker packaged, socket not enabled). No AppArmor profile: `CLAUDE.md` says to add one
  only when a Debian or Ubuntu run shows the unit sandbox is not enough, and `hc-storage-replace` has none.
  Mount visibility, `fstab` and eject come with their kinds.
- **Independent review of the S1 code (read-only Claude reviewer, 2026-12-22):** five findings. Fixed: a
  partition target now inherits its disk's mounts, holders and labels (high); ZFS hot spare and L2ARC
  labels (medium); the partition extent is in the format digest (low). Recorded as residuals in ADR 0019:
  devices held open by a process without mount or holder (VM passthrough), and the by-id relink window
  before exec. A non-Claude reviewer is still required before approval.
- **VM finding:** partitions have no `slaves` directory in sysfs; the first S1 build reported a successful
  GPT write as uncertain on Ubuntu 26.04. Fixed in `6a1b0f1c`.
- **C-1, C-2:** graded 93 on their branches. Claude will take them into the S3 capacity batch and run
  Graphify on the merged result; no action needed now.

## Log

- 2026-12-21: reconciliation done; matrix and this file created; owner authorization recorded.
- 2026-12-21: ADR 0019 (storage write helper) posted for review; C-3 and C-4 can start.
