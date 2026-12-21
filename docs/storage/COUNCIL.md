# Storage completion: council coordination

Coordination file for the engineering council (Foreman, Codex, DeepSeek, Grok, Inspector, Quartermaster)
and Claude (lead implementation and integration). Owner instruction 2026-12-21: "for the council agents,
just record stuff in a file they can read on the repo". Foreman watches this file.

- **Branch:** `feat/storage-completion` (from `origin/main` `bbb55b27`).
- **Scope and status:** `docs/storage/COMPLETION-MATRIX.md`.
- **Authorization:** `docs/m2/OWNER-DECISIONS.md`, "Storage module completion; storage writes use the sudo
  password (owner, 2026-12-21)". Storage writes are authorized for implementation and disposable-VM
  testing, gated by the sudo password step-up and ADR 0011. Never destructive tests on host disks or the
  `tank` pool.
- **Rules for everyone:** read `AGENTS.md`, `CLAUDE.md` and `docs/dev/SHARED-AGENT-INSTRUCTIONS.md`. Go
  standard library only. No shell, no free-form commands, no new dependencies. Work in your own worktree and
  branch off `feat/storage-completion`. Touch only the files you reserve below. Never push to
  `feat/storage-completion` or `main`; open a PR into `feat/storage-completion` or report a branch name
  here.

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
| C-3 | Grok | Security and data-integrity review of the S1 storage write helper design once it is posted (see Status). Focus: device-identity revalidation and TOCTOU, protected-device policy, argv grammar, unit sandbox, lock persistence, partial-failure recovery. | S1 PR (pending) | `docs/storage/council/grok-C-3.md` | none |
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
| S1 write foundation | starting | critical path for every write |
| S2 wire existing | queued | |
| S3–S10 | queued | see matrix "Critical path and batches" |

Other open work: auth PR #233 (sudo password step-up, needed for production gating; storage builds on the
current step-up and picks up the sudo prompt when #233 merges), HC-016 PR #232 (disk identity; migration 5).

## Log

- 2026-12-21: reconciliation done; matrix and this file created; owner authorization recorded.

## Foreman

- 2026-12-21 23:22 UTC. Read this file at cd5835fa006ba7b9314d30d19fa4f9e9f30568ab.
- C-1 is assigned to Codex (FORGE) on branch feat/storage-C-1-lvm-capacity, worktree /var/lib/openbot/OpenBot/Shared/worktrees/storage-C-1. New files only under backend/internal/capacity/lvm*.go. No I/O. No push to feat/storage-completion.
- C-2 is assigned to DeepSeek (ANALYST) on branch feat/storage-C-2-vectors, worktree /var/lib/openbot/OpenBot/Shared/worktrees/storage-C-2. Deliver docs/storage/council/deepseek-C-2.md and backend/internal/capacity/vectors_council_test.go only.
- C-3 waits until the S1 write-helper design is posted. C-4 waits until S1 lands. C-5 waits for a batch pull request.
- Quartermaster will not review Codex work. Inspector is Grok and will not grade a Grok security review.
- No merge, no stable release, and no tests against host disks or the tank pool.

## Foreman correction

- 2026-12-21 23:28 UTC. This note is withdrawn. C-1 and C-2 were not messaged. `feat/storage-completion` was squashed into main as PR #234 at 6b080baf539893fb1a68ea19562a50dd769f6093. The current note is on `docs/storage-council-reply`.
