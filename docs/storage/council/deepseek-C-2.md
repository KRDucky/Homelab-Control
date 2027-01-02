# DeepSeek review: C-2 independent capacity test vectors

- **Agent:** ANALYST / DeepSeek (task C-2)
- **Base commit:** `6b080baf539893fb1a68ea19562a50dd769f6093` (main)
- **Branch:** `feat/storage-C-2-vectors`
- **Worktree:** `/var/lib/openbot/OpenBot/Shared/worktrees/storage-C-2`
- **Deliverables:** `backend/internal/capacity/vectors_council_test.go`, this file

## Summary

Independent (input → expected) capacity vectors derived from authoritative
sources, not from the implementation. They are asserted in
`vectors_council_test.go` against `Calculate` and all pass:

```
cd backend && GOPROXY=off go test -count=1 -race ./internal/capacity/   # ok 1.018s
```

The vectors cover ZFS RAIDZ1/2/3, md RAID5/6/10 with mixed sizes, Btrfs
raid1/raid1c3 with mixed sizes, and SnapRAID parity sizing. LVM RAID5/6
extent-count vectors are documented below as reference values because they
target `CalculateLVM` (task C-1), which is not present at the C-2 base commit
`6b080ba`; they will be assertable once C-1 merges.

## Vector tables

Sizes are in TiB (2^40) unless noted; the test uses exact byte values.

### ZFS RAIDZ1/2/3

Source: `zpoolconcepts(7)`, "A raidz group with N disks of size X with P
parity disks can hold approximately (N-P)*X bytes". The existing model
implements exactly `(N-P) * smallest`.

| Vector | Disks (TiB) | Raw | Usable | Redundancy | Unavailable | Failures |
|---|---|---|---|---|---|---|
| raidz1 mixed | 4, 8, 8, 12, 12 | 44 | 16 | 4 | 24 | 1 |
| raidz2 mixed | 2, 2, 2, 6, 6, 10 | 28 | 8 | 4 | 16 | 2 |
| raidz3 mixed | 3×5, 9, 9 | 33 | 12 | 9 | 12 | 3 |

### md RAID5/6/10 (mixed sizes)

Source: `md(4)`. RAID4/5/6 stripe across all drives, so "extra space on
devices that are larger than the smallest is wasted" (RAID4 wording, applies
to the parity levels); RAID6 "requires N+2 drives to store N drives worth of
data"; RAID10 near pairs adjacent devices into mirrored pairs that are then
striped, so this six-device fixture is three striped pairs.

| Vector | Disks | Raw | Usable | Redundancy | Unavailable | Failures |
|---|---|---|---|---|---|---|
| raid5 | 500, 1000, 1000, 1500 GiB | 4000 GiB | 1500 GiB | 500 GiB | 2000 GiB | 1 |
| raid6 | 1, 2, 2, 2, 3 | 10 | 3 | 2 | 5 | 2 |
| raid10 near | 4, 4, 8, 8, 8, 8 | 40 | 12 | 12 | 16 | 1 |

### Btrfs raid1 / raid1c3 (mixed sizes)

Source: Btrfs RAID profile documentation (`btrfs.readthedocs.io` / kernel wiki).
raid1 keeps 2 copies on 2 distinct devices, raid1c3 keeps 3 copies on 3
distinct devices. The usable size is bounded both by the total (`total/copies`)
and by the largest devices: `usable = min(total/c, (total-L1)/(c-1),
(total-L1-L2)/(c-2), ...)` where L1, L2 are the largest devices.

| Vector | Disks (TiB) | Raw | Usable | Redundancy | Unavailable | Failures |
|---|---|---|---|---|---|---|
| raid1, one large | 2, 3, 10 | 15 | 5 | 5 | 5 | 1 |
| raid1c3, three small bound copies | 10, 2, 2, 2 | 16 | 3 | 6 | 7 | 2 |
| raid1c3 balanced | 6, 6, 6, 6, 6 | 30 | 10 | 20 | 0 | 2 |

### SnapRAID

Source: `snapraid(8)`. Each parity drive must be at least as large as the
largest data drive; usable space is the sum of the data drives.

| Vector | Data (TiB) | Parity (TiB) | Raw | Usable | Redundancy | Unavailable | Failures |
|---|---|---|---|---|---|---|---|
| two parity | 4, 4, 8 | 8, 8 | 32 | 16 | 16 | 0 | 2 |
| three parity | 2, 5, 9 | 9, 9, 9 | 43 | 16 | 27 | 0 | 3 |
| parity too small (constraint) | 3, 5 | 4 | — | — | — | — | `ErrInvalid` |

## ZFS padding, ashift 12 and slop space

`zpoolconcepts(7)` deliberately says a raidz group can hold **approximately**
`(N-P)*X` bytes. The implementation uses that ideal value. Real ZFS capacity
is lower because of three effects the model does not subtract:

1. **Slop space.** OpenZFS reserves 1/32 (~3.125%) of pool space
   (`spa_slop_shift = 5` in `module/zfs/spa_misc.c`), capped at 128 GiB by
   `spa_get_slop_space`, so the pool never reaches a state where it cannot
   allocate internal accounting blocks. This is a real reduction below the
   ideal figure.
2. **RAIDZ allocation padding.** Writes are rounded up to full stripes of
   `(P+1)` sectors (data plus parity); small or misaligned records waste space.
3. **ashift.** Disk blocks are `2^ashift` bytes; ashift 12 means 4096-byte
   sectors. Records are padded to sector boundaries, adding a small per-record
   overhead.

Worked example (raidz1, 5 × 4 TiB): ideal usable is `(5-1)*4 = 16 TiB`.
Applying slop alone (1/32 = 512 GiB, capped at 128 GiB), usable becomes
`16 TiB - 128 GiB = 15.875 TiB`, and padding reduces it further. The
difference is not a code defect against the cited
`(N-P)*X` formula, but the model is an upper bound rather than an exact
allocation result. This should be recorded when the estimate is surfaced to
users.

## LVM RAID5/6 extent-count vectors (reference for C-1)

Source: `lvmraid(7)`. Each `_rimage_#` (data/parity) is paired with an
`_rmeta_#` metadata SubLV of at least 1 extent; raid5 has `N-1` data legs and
1 parity, raid6 has `N-2` data legs and 2 parity. They were written
before C-1's `CalculateLVM` existed; `TestCouncilLVMVectors` in
`backend/internal/capacity/vectors_council_test.go` now asserts them. PE = 4 MiB.

| Profile | Images | PVs (free extents) | Alloc | AllocatedPE | MetadataPE | UsablePE | UsableBytes |
|---|---|---|---|---|---|---|---|
| raid5 | 4 (3+1) | 256 × 4 | normal | 1024 | 4 | 765 | 3060 MiB |
| raid6 | 5 (3+2) | 256 × 5 | normal | 1280 | 5 | 765 | 3060 MiB |
| raid5 mixed | 4 (3+1) | 256, 128, 128, 256 | normal | 512 | 4 | 381 | 1524 MiB |

Derivation for the first row: each leg is 256 extents, of which 1 is `_rmeta_#`
and 255 are `_rimage_#`; `usable = (4-1) * (256-1) = 765` extents.

## Sources cited

- `zpoolconcepts(7)` — RAIDZ "(N-P)*X" parity accounting.
- OpenZFS source (`module/zfs/spa_misc.c`) — slop space `spa_slop_shift = 5` (1/32), capped at 128 GiB by `spa_get_slop_space`.
- `md(4)` — RAID4/5/6 smallest-device limit, RAID6 N+2, RAID10 near layout.
- Btrfs RAID profile documentation (btrfs.readthedocs.io / kernel wiki) — raid1 and raid1c3 copy placement.
- `snapraid(8)` — parity drive at least the largest data drive.
- `lvmraid(7)` — RAID SubLV layout (`_rimage_#` / `_rmeta_#`) and parity counts.

## Commands run

```
cd backend && GOPROXY=off go test -count=1 -race ./internal/capacity/   # ok 1.018s
cd backend && GOPROXY=off go vet ./internal/capacity/                    # clean
gofmt -l internal/capacity/vectors_council_test.go                       # no output
```

No host disks or `tank` pool touched; no push; no new dependencies (Go
standard library only).
