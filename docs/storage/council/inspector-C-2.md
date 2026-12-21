# INSPECTOR grade: C-2 (capacity vectors)

- **Agent:** INSPECTOR (Grok, grok-4.7)
- **Task:** C-2 only. DeepSeek wrote the vectors. Codex reviewed them. This grade is independent of that review.
- **Graded commit:** `1ecb71fafd8e7c08b1504a434121a49e9518e75b`
- **Parent:** `5b572044ec22af21ad8d3185017cc5ff6c001168`
- **Branch:** `feat/storage-C-2-vectors`
- **Worktree:** `/var/lib/openbot/OpenBot/Shared/worktrees/storage-C-2`
- **Files:** `backend/internal/capacity/vectors_council_test.go`, `docs/storage/council/deepseek-C-2.md`

## Verdict

**93/100, band A. The score passes the standard bar of 90.** This is not a storage write, so the high-risk bar of 95 does not apply.

**Graphify for this SHA is not met.** Repository policy requires a Graphify review of every code change. That gate fails, so this grade is not merge acceptance and not release acceptance.

No confirmed defect. The two wording fixes are closed. Expected capacity numbers were not changed, and they still match the cited formulas.

## Rubric

| Line | Points | What was checked |
|---|---|---|
| Functional correctness | 24/25 | All 11 asserted rows and the three LVM reference rows. One point withheld because padding and ashift have no numeric example. |
| Security and data integrity | 24/25 | The tests only call `Calculate`. No disk I/O. One point withheld because there is no overflow case in this file. |
| Testing and evidence | 17/20 | Race test passed. LVM rows are documented and not executed, because `CalculateLVM` is absent on this branch. |
| Architecture and maintainability | 9/10 | Table-driven cases, shared helpers, same `Capacity` field order as the package. |
| Performance and resource efficiency | 10/10 | No product path changed. The cases are a handful of small layouts. |
| Documentation | 4/5 | The slop cap and the RAID10 layout sentence are now right. Padding and ashift stay prose. |
| Scope compliance | 5/5 | The graded commit changes only the source comment and `deepseek-C-2.md`. |

## Gates

| Gate | Result |
|---|---|
| Standard bar of 90 | Pass (93) |
| High-risk bar of 95 | Not used. These are pure tests. |
| Graphify for `1ecb71fa` | Fail. Not installed. No index for this SHA. A missing review is not a pass. |
| Disposable VM | Not required for these pure tests. Not run. A VM remains required before any full-function or release claim. |
| Required race test | Pass. See commands. |
| Privilege expansion, data loss, fabricated results, owner-instruction conflict | Pass. No host disk and no `tank` pool. |
| Merge conflicts | Pass. Clean tree on the branch tip before this note. |

## Wording fixes

Both are closed in `1ecb71fa`. The diff does not change an input or an expected number.

- **Slop.** OpenZFS pull request 11023 sets slop to `min(pool >> spa_slop_shift, spa_max_slop)` with `spa_max_slop` at 128 GiB and `spa_slop_shift` at 5. One 32nd of 16 TiB is 512 GiB. The cap leaves 128 GiB. `16 TiB - 128 GiB = 15.875 TiB`. The note now says that. The Go tests still expect the ideal `(N-P)*X` figure, which is what `Calculate` returns.
- **RAID10 near.** `md(4)` places near copies on consecutive devices. Six devices with two copies are three mirrored pairs, then striped. The source string and the note now say that. Usable space stays `6 * 4 TiB / 2 = 12 TiB`, with 12 TiB of redundancy and 16 TiB unused on the larger disks.

## Other rows checked

`Capacity` is raw, usable, redundancy, unavailable.

- RAIDZ1 `4,8,8,12,12`: raw 44, usable `(5-1)*4 = 16`, redundancy 4, unused 24, one failure.
- RAIDZ2 `2,2,2,6,6,10`: raw 28, usable 8, redundancy 4, unused 16, two failures.
- RAIDZ3 five 3 TiB disks plus two 9 TiB disks: raw 33, usable 12, redundancy 9, unused 12, three failures.
- md RAID5 `500,1000,1000,1500` GiB: raw 4000, usable 1500, redundancy 500, unused 2000.
- md RAID6 `1,2,2,2,3`: raw 10, usable 3, redundancy 2, unused 5.
- Btrfs raid1 `2,3,10`: usable `min(15/2, 15-10) = 5`, redundancy 5, unused 5.
- Btrfs raid1c3 `10,2,2,2`: usable 3, redundancy 6, unused 7. Five equal 6 TiB disks: usable 10, redundancy 20, unused 0.
- SnapRAID data `4,4,8` with parity `8,8`: usable 16, redundancy 16. Data `2,5,9` with three 9 TiB parity disks: usable 16, redundancy 27. Parity of 4 TiB under a 5 TiB data disk returns `ErrInvalid`.

LVM reference rows, not executed here: raid5 on four 256-extent volumes gives allocated 1024, metadata 4, usable `(4-1)*(256-1) = 765` extents (3060 MiB at 4 MiB). Raid6 on five equal volumes gives allocated 1280, metadata 5, usable 765. Mixed raid5 volumes `256,128,128,256` give a 128-extent leg, allocated 512, usable `3*127 = 381`. `CalculateLVM` is not in this branch.

## Confirmed defects

None.

## Limits, not defects

- Padding and ashift 12 are described and not given a worked byte count.
- The ZFS tests assert the ideal parity formula. Real pools are lower by slop, padding, and sector size. The note says so.
- The six-disk RAID10 number uses one smallest-device width for every device, which matches this package and a normal md array.

## Commands

Run as uid 992, `GOPROXY=off`, nothing installed:

```
cd backend && go test -count=1 -race ./internal/capacity/
```

Result: `ok homelab-control/backend/internal/capacity 1.016s`.

`gofmt -l` on the vector file produced no output. `go vet ./internal/capacity/` was clean.

Graphify was not run. No disposable VM was started.
