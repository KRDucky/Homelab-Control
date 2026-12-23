# DeepSeek read-only check: S2 findings (PR 243)

- **Agent:** ANALYST / DeepSeek (task S2-findings)
- **Checked commit:** `8f30a68aed29d45d03ed011680c5bdfec6fbffbc` on `origin/fix/storage-s2-review`
  (PR 243), parent `aac08377f8c693c100e1f803205a258453ab8c16` (main).
- **Seven files match `5c09e6b7`:** yes. `device.go`, `identity.go`, `identity_test.go`,
  `storageapply_test.go`, `StorageWrite.tsx`, `StorageWrite.test.tsx` and `storageWrite.ts` have
  identical blobs at `8f30a68` and `5c09e6b70234cada46bacead1a38dd97370d27db` (each the same
  `318 insertions, 16 deletions`). The recreated wire branch is a re-plant of the same change, not
  the open PR.
- **Verdict:** all six claims are **closed** (present as described). Findings are from reading the
  code and running the backend tests, not from the commit message.

## Claim 1 — by-id `-partN` must resolve to that partition, whole-disk to a whole disk: closed

`backend/internal/storageapply/device.go`:

- `:92` `partSuffix = regexp.MustCompile(`-part([1-9][0-9]{0,3})$`)`.
- `:96` `inspectNode` is split out of `Inspect` (which now resolves the link, then calls
  `inspectNode`), so a sysfs fixture can drive the real partition path.
- `:125` `matchesName(byID, name, ok)` is called before the extent read; `:162-178` refuses with
  `CodeConflict` (all `... nothing was written`) for: a whole-disk name resolving to a partition
  (`:166`), a `-partN` name resolving to a whole disk (`:170`), and a `-partN` name resolving to a
  different partition number read from `/sys/class/block/<name>/partition` (`:177`).

Because both review and apply call `Inspect`, both refuse on a mismatched name. Test
`TestInspectRefusesAPartitionNameThatResolvesElsewhere` (`storageapply_test.go`) drives `inspectNode`
directly over the three mismatch cases and the two correct cases.

## Claim 2 — a lost answer after the apply request left is uncertain, the view refreshes, and no new review is offered until the person confirms; a refused sudo password means nothing ran: closed

`frontend/app/src/pages/StorageWrite.tsx`:

- `:55` new `unknown` state; `:86` `sent` is set only after the optional `stepUp` succeeds and just
  before the `apply` await (`:89`).
- `:95` `answered = e instanceof ApiError && e.status < 500 && e.code !== 'outcome_unknown'`.
- `:96-104` when `sent && !answered && !(401)`, it `setUnknown(...)` with either the
  `outcome_unknown` message or "The request to write was sent, but no answer came back, so the
  write may or may not have run.", and calls `onWritten?.()` (the view refreshes).
- `:120-121` the uncertain banner blocks the review button (`!plan && !unknown && ...` at `:124`)
  until the person clicks "I have checked the disk" (`setUnknown(null)`).
- A refused sudo password: `stepUp` throws before `sent` is set, so it falls to `fail(e)`; a 401 is
  also excluded from the uncertain branch. The test `treats a failed sudo password as nothing run`
  (`StorageWrite.test.tsx`) shows a 403 `invalid_credentials` → "sudo password is not correct",
  no "Uncertain" banner, and the review button remains.

Transport failure (`TypeError('network down')`) and `outcome_unknown` (502 with
`code: outcome_unknown`) are both covered by the two `reports an uncertain write when ...` tests,
which assert the `/Uncertain\./` banner, no "retries automatically", `onWritten` called, no review
button until "I have checked the disk" is clicked.

## Claim 3 — the typed confirmation needs an observed, unambiguous serial; no fallback: closed

`frontend/app/src/storageWrite.ts`:

- `:140-143` `observedSerial(disk)` filters `identifiers` for `kind === 'serial'`, and returns
  `undefined` unless there is exactly one, it is not `ambiguous`, and it has a value; otherwise it
  returns that single serial. No fallback to `persistent_id` or a by-id/WWN name.

`StorageWrite.tsx` `:222` (PartitionWrite) and `:258` (Ext4Format) use `observedSerial`; when absent
they render `NO_SERIAL` (`:209`) and offer no write. `labelSerial` is no longer imported. The two
`offers no write for a disk with no serial` / `an ambiguous serial` tests assert the `no serial of
its own` banner and no review button.

## Claim 4 — cancelling or starting a review forgets the password and typed serial: closed

`StorageWrite.tsx` `:65-68` `clearConfirm` clears both `typed` and `password`; it is called at the
start of `doReview` (`:73`), in the `finally` of `doApply` (`:107`), and on the Cancel button
(`:175-176`). Test `forgets the password and serial when the review is cancelled` re-opens the
review after a cancel and asserts both fields are empty.

## Claim 5 — the partition identity test runs through inspection: closed

`backend/internal/storageapply/storageapply_test.go`:

- `partitionTree` builds a real sysfs tree (block vda with vda1/vda2, serial `HCTESTA01`, symlinks,
  holders/slaves, device nodes) and `TestInspectReadsTheParentIdentityOfAPartition` calls
  `inspectNode(byID, "vda1", "8:1")`: it asserts `Identities == ["serial:HCTESTA01"]` and
  `Extent == "2048 1048576"`, and with `clone` set that `Shared["serial:HCTESTA01"] == "vdb"`. So the
  partition identity path runs through inspection, not a hand-built fact.

## Claim 6 — a VPD 0x80 page whose length passes the page end is no identity: closed

`backend/internal/storageapply/identity.go` `:57-58`: `if n > len(page)-4 { return "" }` (previously
it clamped `n` to the page), and `identity_test.go` `TestVPDSerial` now asserts the truncated page
(`{0, 0x80, 0, 40, 'X','Y','Z'}`) yields `""`.

## Out of scope here (not treated as checked)

- Finding 2 (post-write identity check) is claimed fixed at `f2d651d` on PR 239; not re-checked here.

## Evidence

Ran (non-root, `GOPROXY=off`, fixtures only, no host disk):

```
cd backend && GOPROXY=off go test -count=1 ./internal/storageapply/
```

Result: `ok`; `TestVPDSerial`, `TestInspectRefusesAPartitionNameThatResolvesElsewhere`, and
`TestInspectReadsTheParentIdentityOfAPartition` pass individually under `-run`.

Frontend tests were not run: `frontend/app/node_modules` is absent and installing tools is not
permitted. The `StorageWrite.test.tsx` cases were reviewed by reading them.

Read-only; only this new file is written. `COUNCIL.md` and product code are untouched.
