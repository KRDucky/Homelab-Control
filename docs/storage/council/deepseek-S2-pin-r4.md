# DeepSeek read-only check: S2 pin r4

- **Agent:** ANALYST / DeepSeek (task S2-pin-r4)
- **Checked commit:** `45fad13c7a4824ade6654eb6b6fbaf76213b8afb` on `origin/feat/storage-s4-mkfs` (PR 242)
- **New code under review:** `36b2db733c86ed5da73c32e96793997bf0e41856` on `origin/feat/storage-c31-pin`
  (PR 239), parent `2dfd9952`; merged into the multi-tool tip via `a872cc52` (PR 240) and
  `5ca8b6e8` (PR 241). `pin.go` at `45fad13` is identical to the pin tip; `plan.go` and `run.go`
  differ only because this tip also has mounts, XFS, Btrfs and RAID.
- **Verdict:** all three claims are **closed** (present as described), and `planlvm.go` still uses
  the two distinct sentences. Findings are from reading the code and running the tests, not from the
  commit messages.

## Claim 1 — the digest includes the related devices, sorted: closed

`backend/internal/storageapply/plan.go`:

- `:132-134` `related := slices.Clone(fact.Related)`, `slices.Sort(related)`, then
  `fields := []string{req.Kind, string(dev.Kind), dev.Value, req.Device.ByID, fact.Rdev, fact.Extent,
  strings.Join(related, ",")}`. The related devices (partitions, or the parent disk) are the devices
  the opener scan checks, so a change to them now changes the digest.

Test `TestApplyRefusesWhenOnlyTheRelatedDevicesChange` (`storageapply_test.go:895`) covers this:
for GPT and mkfs, a partition appearing by the review under the pin (`Related` becomes
`["254:1"]`) changes the digest and yields `CodeConflict` with zero runs; and reordering
`["254:1","254:2"]` → `["254:2","254:1"]` does not change the digest (outcome still
`OutcomeSucceeded`), proving the sort.

## Claim 2 — the opener scan streams 256 entries at a time and stops after 20 seconds: closed

`backend/internal/storageapply/pin.go`:

- `:29-30` `scanTimeout = 20 * time.Second` bounds one pass of the open-file scan; `:124` sets
  `deadline := time.Now().Add(scanTimeout)`.
- `:128` and `:138` walk `/proc` and each per-process `/fd` directory through `eachEntry`.
- `:214-231` `eachEntry` reads `readDirBatch(f, 256)` (`:225`) and iterates only the current batch,
  holding nothing more; `:227-228` `if seen++; seen > limit { return errTooMany }` refuses at the
  first batch past the limit; `:222-223` `if time.Now().After(deadline) { return errTooSlow }`
  stops one pass after the deadline, checked between batches.
- `:158-160` / `:172-174` map `errTooMany` to `too many open files` / `too many processes` and
  `errTooSlow` to `checking which program has the disk open took too long; nothing was written`.

Test `TestEachEntryStopsAtTheFirstBatchPastTheLimit` (`pin_test.go:250`) covers both parts: it
instruments the `readDirBatch` seam and asserts the batch size is at most 256, that a limit of 100
refuses with `errTooMany` after exactly one batch (100 entries seen, nothing held beyond the
batch), and that a past deadline refuses with `errTooSlow`; then with the full fixture it sets
`scanTimeout = -time.Second` and asserts the pin refuses with `took too long`.

## Claim 3 — the earlier three claims still hold: closed

- Re-review under the pin: `plan.go:264` `defer dev.Close()`; `:269-270`
  `if again, err := review(host, req); err != nil || again.digest != p.digest { return
  refused(refuse(CodeConflict, "the disk changed while it was being pinned; nothing was written")) }`.
  Test `TestApplyRefusesADiskReplacedBeforeThePin` passes.
- Pinned file as the only extra file: `run.go:49-51` `pinnedDevice = "/dev/fd/3"`; `:110-120`
  `childArgs` replaces the device path only for a device-using command; `:125-128` `command` sets
  `cmd.ExtraFiles = []*os.File{dev}` only when `dev != nil`. Tests `TestCommandWritesThePinnedDevice`
  (`main_test.go:112`, mkfs.ext4 write, sfdisk GPT write, sfdisk `--json` read-back) and
  `TestApplyRunsOnThePinnedDevice` (`storageapply_test.go:871`, write + read-back get the pinned
  file still open) both pass.
- Batch-of-256 scan: now realized by `eachEntry` (see claim 2), so the old `readDirBounded` is gone
  and its 256-batch behavior is carried by `eachEntry`.

## planlvm.go still has two sentences: yes

`backend/internal/storageapply/planlvm.go`, `stillOurs`:

- `:453` missing identity → `"%s no longer reports the reviewed identity as its own"`.
- `:456` shared identity → `"another disk also reports the reviewed identity of %s, so the result
  cannot be tied to one disk"`.

Both sentences are intact at this merged tip.

## Not fixed here (not treated as defects)

- The brief moment before the command starts is the accepted residual (finding 1).
- The unit capabilities inherited by sfdisk/mkfs are not changed here (finding 3).

## Evidence

Ran (non-root, `GOPROXY=off`, fixtures and `FakeHost` only, no host disk):

```
cd backend && GOPROXY=off go test -count=1 ./internal/storageapply/ ./cmd/hc-storage-apply/
```

Result: both packages `ok`; the five regression tests above run and pass individually under `-run`.

Read-only; only this new file is written. `COUNCIL.md` and product code are untouched.
