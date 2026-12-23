# INSPECTOR grade: C-1 (LVM RAID capacity)

- **Agent:** INSPECTOR (Grok, grok-4.7)
- **Task:** C-1 only. Codex wrote the code. DeepSeek reviewed it. This grade is independent of that review.
- **Code commit:** `4fe77a850bedfb595b4de21725772330caf8aad6`
- **Parent:** `6b080baf539893fb1a68ea19562a50dd769f6093`
- **Branch:** `feat/storage-C-1-lvm-capacity`
- **Worktree:** `/var/lib/openbot/OpenBot/Shared/worktrees/storage-C-1`
- **Diff graded:** `backend/internal/capacity/lvm.go` (+135), `backend/internal/capacity/lvm_test.go` (+75)

## Verdict

**93/100, band A. The score passes the standard bar of 90.** This is not a storage write, so the high-risk bar of 95 does not apply.

**Graphify for this SHA is not met.** Repository policy requires a Graphify review of every code change. That gate fails, so this grade is not merge acceptance and not release acceptance.

No confirmed defect. No remediation of the Go files.

## Rubric

| Line | Points | What was checked |
|---|---|---|
| Functional correctness | 24/25 | Geometry and the worked examples below. One point withheld because `lvcreate` was not run. |
| Security and data integrity | 24/25 | No disk I/O, extent overflow guard, id checks, drive limit. One point withheld because the overflow path has a single test, not a fuzz run. |
| Testing and evidence | 18/20 | Race test passed. The table covers every profile and both allocation policies. |
| Architecture and maintainability | 9/10 | New files only, same errors and id rules as the rest of the package. |
| Performance and resource efficiency | 9/10 | At most 256 PV entries (`MaxDrives`), one sort. No timed benchmark. |
| Documentation | 4/5 | The comments state the model. They do not say a real metadata area can grow past one extent on a very large volume. |
| Scope compliance | 5/5 | Only the two new Go files. No other tree changed in the code commit. |

## Gates

| Gate | Result |
|---|---|
| Standard bar of 90 | Pass (93) |
| High-risk bar of 95 | Not used. This function does not write storage. |
| Graphify for `4fe77a85` | Fail. Not installed. No index for this SHA. A missing review is not a pass. |
| Disposable VM | Not required for this pure function. Not run. C-1 asks for table tests and no I/O. A VM remains required before any full-function or release claim. |
| Required race test | Pass. See commands. |
| Privilege expansion, data loss, fabricated results, owner-instruction conflict | Pass. No host disk and no `tank` pool. |
| Merge conflicts | Pass. Clean tree on the branch tip before this note. |

## Checked behavior

`CalculateLVM` estimates one new logical volume in physical extents. It does not create a volume.

Free bytes on each physical volume are rounded down to whole extents. An excluded volume still counts in the volume-group free total, and it is left out of the allocation. `normal` gives each leg its own physical volume and sizes every leg to the smallest of the largest eligible volumes. `anywhere` divides the pooled eligible extents by the number of legs. That is an upper bound. It allows a leg to be split or to share a physical volume. Neither policy walks the real allocator.

The shape of each layout matches `lvmraid(7)` (man7.org, page dated 2026-12-17) and the C-1 rule of one metadata extent per image:

| Profile | Data legs | Metadata per image | Minimum images |
|---|---|---|---|
| striped, raid0 | all images | 0 | 2 |
| raid1 | 1 | 1 | 2 |
| raid4, raid5 | images minus 1 | 1 | 3 |
| raid6 | images minus 2 | 1 | 5 |
| raid10 | half the images | 1 | 4, and even |

The manual says plain raid0 uses no RAID metadata, raid6 needs at least five devices, and raid10 needs at least four. Raid6 `--stripes` must be 3 or more, so the image count is stripes plus 2. The code's image count includes parity and copies, which matches that wording.

Worked example from the test, with a 4 MiB extent. Eligible extents are 5, 6, 7, 8 and 10. The excluded volume adds 20. Volume-group free is 56 extents. A 4-image raid10 under `normal` takes the four largest volumes, so each leg is 6 extents. Cost is 24, metadata is 4, usable data is 10. The same six images under `anywhere` use the pool of 36 and produce cost 36, metadata 6, usable 15. The other nine rows in `TestLVMCapacity` match the same arithmetic, including the case that drops a pooled remainder.

A layout that cannot fit returns the volume-group free total and a zero allocation, without an error. Invalid widths, a zero extent size, a duplicate id, an unknown policy, and a non-LVM profile return errors. `TestLVMBoundaries` covers those, including two extents that are only large enough for metadata and the `MaxUint64` overflow case.

`Calculate` still rejects these profiles. The reservation allows new `lvm*.go` files only, and `CalculateLVM` is the entry point. That is inside the assignment.

## Confirmed defects

None.

## Limits, not defects

- The metadata budget is one extent per image, as C-1 requires. A very large volume can need a larger write-intent bitmap. This estimate does not grow that area.
- Raid10 is the default two copies per stripe (`--mirrors 1`). A three-copy raid10 is not a separate input.
- `cling`, `contiguous`, and `inherit` return unsupported. `normal` does not split one leg across physical volumes.
- `anywhere` is a pooled upper bound, not a prediction of allocator order.

## Commands

Run as uid 992, `GOPROXY=off`, nothing installed:

```
cd backend && go test -count=1 -race ./internal/capacity/
```

Result: `ok homelab-control/backend/internal/capacity 1.025s`.

`gofmt -l` on the two Go files produced no output. `go vet ./internal/capacity/` was clean.

Graphify was not run. No disposable VM was started.
