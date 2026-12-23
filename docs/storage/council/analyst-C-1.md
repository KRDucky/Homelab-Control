# ANALYST review: C-1 (LVM RAID capacity)

- **Agent:** ANALYST (DeepSeek)
- **Task:** C-1 — native LVM2 RAID capacity profiles in `internal/capacity`
- **Commit:** `4fe77a850bedfb595b4de21725772330caf8aad6`
- **Parent:** `6b080baf539893fb1a68ea19562a50dd769f6093`
- **Branch:** `feat/storage-C-1-lvm-capacity`
- **Worktree:** `/var/lib/openbot/OpenBot/Shared/worktrees/storage-C-1`
- **Diff:** `backend/internal/capacity/lvm.go` (+135), `backend/internal/capacity/lvm_test.go` (+75)

## Verdict

**No confirmed defects.** The geometry, allocation model and boundary handling match
`lvcreate(8)` and `lvmraid(7)`, the tests are internally consistent, and `go test -race`
passes as non-root with `GOPROXY=off`. No remediation requested.

## Scope and method

Read-only review. I did not edit `lvm.go` or `lvm_test.go`. The only file written is this
report. I inspected the two changed files, the surrounding `capacity` package
(`capacity.go`, `README.md`, `COUNCIL.md`), and the local `lvmraid(7)` and `lvcreate(8)`
man pages. Commands run:

```
cd backend && GOPROXY=off go test -count=1 -race ./internal/capacity/   # ok 1.019s
cd backend && GOPROXY=off go vet ./internal/capacity/                   # clean
gofmt -l internal/capacity/lvm.go internal/capacity/lvm_test.go         # no output
```

## Claims verified

### 1. Plain raid0 and striped use no rmeta — CONFIRMED

`lvmGeometry` returns `meta = 0` for both `LVMStriped` and `LVMRAID0` (`lvm.go:115-116`).
`lvmraid(7)` states for raid0: "No RAID metadata is used." A striped LV is a non-RAID
segment type and likewise carries no `_rmeta_#` SubLV. The test vectors assert
`metadata == 0` for both profiles (`lvm_test.go`, "stripe" and "no rmeta" cases).

### 2. One rmeta SubLV per image for raid1/4/5/6/10 — CONFIRMED

`lvmGeometry` returns `meta = 1` for `LVMRAID1`, `LVMRAID4`, `LVMRAID5`, `LVMRAID6` and
`LVMRAID10` (`lvm.go:117-129`). `lvmraid(7)` lists an `_rmeta_#` SubLV paired with every
`_rimage_#` for each of these levels, so `MetadataPE = width * meta` (`lvm.go:105`) is the
correct total. This matches the C-1 spec ("per-image metadata subLV of 1 extent each").

### 3. Data geometry per level — CONFIRMED

`lvmGeometry` returns the correct usable fraction `data`:

| Profile | `data` | `meta` | Minimum `width` | Source |
|---|---|---|---|---|
| `lvm2/striped`, `lvm2/raid0` | `width` | 0 | 2 | raid0: "No RAID metadata"; striped has none |
| `lvm2/raid1` | 1 | 1 | 2 | every `_rimage_#` is a full copy |
| `lvm2/raid4`, `lvm2/raid5` | `width - 1` | 1 | 3 | one parity leg |
| `lvm2/raid6` | `width - 2` | 1 | 5 | two parity legs; "at least five rimage" |
| `lvm2/raid10` | `width / 2` | 1 | 4 (even) | two copies per stripe, "at least four rimage" |

The minimum widths match `lvmraid(7)` ("At least three" for raid4/5, "At least five" for
raid6, "At least four" for raid10) and are enforced by `lvmGeometry` falling through to
`ErrInvalid`, with table tests at `lvm_test.go:58-62`.

### 4. "Normal" assumes distinct whole legs — CONFIRMED

`CalculateLVM` filters excluded PVs, requires `len(free) >= l.Images`, sorts ascending and
takes `leg = free[len(free)-l.Images]` (`lvm.go:92-94`), i.e. the smallest of the
`Images` largest PVs. Each whole leg (its `_rmeta_#` plus `_rimage_#`) therefore sits on
its own PV. `lvcreate(8)` documents `--alloc normal` as "not placing parallel stripes on
the same PV", which is exactly this constraint. The doc comment on `CalculateLVM`
(`lvm.go:46-52`) also records that allocator search order and fragmentation are not
simulated.

### 5. "Anywhere" is a pooled upper bound — CONFIRMED

For `l.Alloc == "anywhere"`, `leg = eligible / width` (`lvm.go:96`) pools every eligible
(non-excluded) PE and divides evenly across legs, with no per-PV or failure-domain
constraint. `lvcreate(8)` documents `--alloc anywhere` as using PEs "even if it reduces
performance, e.g. by placing two stripes on the same PV", so the pooled value is an upper
bound, not a guaranteed layout. This is also stated in the doc comment.

### 6. VG free vs allocatable and mixed-size PVs — CONFIRMED

- Excluded PVs add to `VGFreePE` only, not to the eligible pool (`lvm.go:83-85`),
  matching the `LVMPV.Excluded` contract ("Excluded PVs contribute to VG free space only").
- A layout that cannot fit returns `VGFreePE` with zero allocation (`lvm.go:89-91,100-101`).
- Mixed-size PVs are handled per-PV: each PV contributes `FreeBytes / PEBytes` extents,
  and per-PV tails are not combined (`lvm_test.go`, "Per-PV tails cannot be combined").

## Speculative concerns (not defects)

These are forward-looking limits of the model. None is a correctness bug in this diff.

1. **Metadata budget of exactly 1 extent is a floor, not the exact LVM size.**
   `lvmraid(7)` shows `[lv_rmeta_0] linear 3.00m` for a 300 GB raid1 conversion, and the
   RAID metadata bitmap scales with array size (1 bit per region). For very large arrays
   the real `_rmeta_#` can exceed 1 extent, in which case `UsablePE = data * (leg - meta)`
   (`lvm.go:106`) over-estimates usable space. For typical homelab sizes the budget is
   sufficient or conservative. The code explicitly labels this "Budget one PE per rmeta
   for this model" (`lvm.go:110`), and it matches the C-1 spec, so this is a documented
   modelling limit rather than a defect.

2. **raid10 is fixed to the default near-2 (two copies).** The model hard-codes
   `data = width / 2` and cannot express near-3/offset/far layouts. The struct comment
   records "RAID10 uses two copies per stripe", and two copies is the LVM default.

3. **The new profiles are standalone.** `LVMRAID0..LVMStriped` and `CalculateLVM` are not
   wired into `Calculate`/`CalculateGroup` in `capacity.go` (which still only knows
   `LVMLinear`). This is consistent with the C-1 reservation ("new files only"); integration
   is a follow-up. Passing an LVM RAID profile to `Calculate` today returns `ErrUnsupported`.

4. **"Normal" is a best-case bound.** Taking the `Images` largest PVs maximizes the
   smallest leg, but real `--alloc normal` is an allocator search over contiguous space
   that can return less. This is acknowledged in the doc comment and is the reason
   `anywhere` exists as the upper bound.

## Evidence summary

- `go test -count=1 -race ./internal/capacity/` → `ok homelab-control/backend/internal/capacity 1.019s` (non-root, `GOPROXY=off`).
- `go vet ./internal/capacity/` → clean; `gofmt -l` → no output.
- Man-page sources: `lvmraid(7)` (SubLVs, raid0 "No RAID metadata", raid4/5/6/10 minimums), `lvcreate(8)` (`--alloc normal`/`anywhere`, `--stripes` parity accounting).
- `lvm_test.go` covers all seven profiles, three allocation policies (normal/anywhere + reject `inherit`), duplicate PV, overflow, and `MaxDrives+1`.

## Not run

No host disks or `tank` pool touched. No `Graphify`, VM, `make check`, or package install.
No push; the branch remains at `4fe77a8` with only this report added.
