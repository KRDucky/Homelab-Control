# DeepSeek read-only check: S2 extent

- **Agent:** ANALYST / DeepSeek (task S2-extent)
- **Checked commit:** `af1db8992a14521b69b86a5b7f3bd2450e3861fe` on `origin/feat/storage-s4-mkfs`
  (PR 242). New code under review is `45571fbd38399a57c0456d9491febfa45ed5b359` on
  `origin/feat/storage-c31-pin` (PR 239), parent `9c2c2401` (merge of main `aac08377` into
  `36b2db7`); merged into the multi-tool tip via `19210459` and `3b150c18`. `plan.go` at `af1db89`
  differs from `45571fb` because this tip also has mounts, XFS, Btrfs and RAID.
- **Verdict:** claim 1 is **closed** (code correct); the exit-0 branch is covered by a test, the
  exit-non-zero branch is implemented but not covered by a dedicated test. Claim 2 items are all
  still present. The storage page files at `45571fb` do **not** match `8f30a68`.

## Claim 1 — the reviewed partition start and size are checked again after the write: closed

`backend/internal/storageapply/plan.go`:

- `:60-63` the plan now records `extent` (the reviewed partition start and size; `""` for a whole
  disk), set from `fact.Extent` at review (`:122`).
- `:315-318` in `classify`, after the identity check:
  - `case after.Extent != p.extent && exit == 0:` → `OutcomeUncertain`, "exited 0, but the
    partition no longer has the reviewed start and size, so the result is not verified."
  - `case after.Extent != p.extent:` → `OutcomeUncertain`, "failed and the partition no longer has
    the reviewed start and size, so the result is not verified."

So a partition that moved is uncertain whether the command exited 0 or failed.

Test coverage: `TestApplyIsUncertainWhenTheIdentityChanged` (`storageapply_test.go`) adds a `moved`
case (`Extent: "4096 1048576"`, expected words "no longer has the reviewed start and size") and
asserts `OutcomeUncertain` for both `gptReq()` and `mkfsReq()`. This exercises the **exit-0** branch
(the `FakeHost` exits 0). The **exit-non-zero** branch (`plan.go:317-318`) is present in the code but
has no dedicated test that runs a command to a non-zero exit with a changed extent; noted as a minor
untested gap, not a defect. `TestApplyIsUncertainWhenTheIdentityChanged` passes.

## Claim 2 — the earlier protections are still present (not regraded): yes

At `af1db89`:

- Related-device digest, sorted: `plan.go:133-135` `related := slices.Clone(fact.Related)`,
  `slices.Sort(related)`, and `strings.Join(related, ",")` in the digest fields.
- Refusal while the pin is held: `plan.go:265` `defer dev.Close()`, `:270-271`
  `if again, err := review(...); err != nil || again.digest != p.digest { refused(CodeConflict,
  "the disk changed while it was being pinned; nothing was written") }`.
- 256-at-a-time scan with a 20-second stop: `pin.go:29-30` `scanTimeout = 20 * time.Second`,
  `:124` deadline, `:128`/`:138` `eachEntry`, `:208` `readDirBatch` seam, `:214`/`:225`/
  `:227` the 256-batch loop and `seen > limit` refusal.
- Extra open file: `run.go:49-51` `pinnedDevice = "/dev/fd/3"`, `:125-128` `command` sets
  `cmd.ExtraFiles = []*os.File{dev}` only when a device is used.

These are unchanged from the earlier S2-pin reviews; not re-evaluated here.

## Storage page files at 45571fb vs 8f30a68: they differ

`StorageWrite.tsx`, `StorageWrite.test.tsx`, and `storageWrite.ts` at `45571fb` have different blobs
from `8f30a68`. The pin branch carries the pre-findings frontend. Specifically, at `45571fb`:

- **Lost answer** (`StorageWrite.tsx:82-94`): there is no `unknown` state, no `outcome_unknown`
  special-case, and no "I have checked the disk" gate. A transport failure, 5xx or `outcome_unknown`
  after `apply` throws and lands in `catch { fail(e) }`, i.e. it is shown as an ordinary error (the
  review button reappears) rather than reported as uncertain with a view refresh and a hold on new
  reviews.
- **Typed serial** (`storageWrite.ts:32-40`, `StorageWrite.tsx:16`): the page uses `confirmSerial`,
  which returns the single serial identifier that is `kind === 'serial'`, not `ambiguous`, not an
  NVMe controller serial (`scope !== 'controller'`), and non-blank; null when there is not exactly
  one, in which case the page withholds the write. No fallback to a persistent id or kernel name.
  (`8f30a68` replaced this with `observedSerial`, which drops the controller-scope filter and uses a
  count of exactly one.)
- **Forgetting the password and typed serial** (`StorageWrite.tsx:67-70` `forget`, called at the
  start of `doReview`, in the `run` `finally`, and on Cancel): this behavior is already present and
  matches the later `clearConfirm`.

## Out of scope / not regraded

- ADR 0019 stays Proposed; no score is copied or assigned.

## Evidence

Ran (non-root, `GOPROXY=off`, fixtures only, no host disk):

```
cd backend && GOPROXY=off go test -count=1 ./internal/storageapply/ ./cmd/hc-storage-apply/
```

Result: both packages `ok`; `TestApplyIsUncertainWhenTheIdentityChanged` passes individually under
`-run`. Frontend tests were not run (`node_modules` absent, install not permitted); the page behavior
was established by reading the source.

Read-only; only this new file is written. `COUNCIL.md` and product code are untouched.
