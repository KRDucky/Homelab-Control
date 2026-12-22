# DeepSeek read-only check: S2 serial confirmation (c31 pin)

- **Agent:** ANALYST / DeepSeek (task S2-serial)
- **Checked commit:** `98018c0ec2ab63ce0795e2b3c23bcb306c03f516` on `origin/feat/storage-c31-pin`
- **Parent:** `1a3370d811c4fec7eb977c12b05fa5ce6c16cdd9`
- **Verdict:** all three claims are **closed** at `98018c0`. Findings below come from reading the
  code and tests at that commit, not from the commit message.

## Claim 1 — `confirmSerial()` is the single serial to type: closed

- `frontend/app/src/storageWrite.ts:32` `confirmSerial(disk)` keeps only identifiers with
  `kind === 'serial'`, `!ambiguous`, and `scope !== 'controller'`, trims the value, drops
  blank ones, and returns the value only when exactly one unique value remains; otherwise `null`.
  So it is not ambiguous, not an NVMe controller serial, and not blank. It never reads
  `persistent_id` or the kernel name, so neither is offered as the text to type.
- `frontend/app/src/pages/StorageWrite.tsx:198` `PartitionWrite` computes
  `serial = confirmSerial(disk)` and, at `:199-203`, withholds the review button and shows
  `NO_SERIAL` (the "does not report exactly one serial of its own" reason, `:20-22`) when `null`.
- `StorageWrite.tsx:241` `Ext4Format` does the same (`serial = disk ? confirmSerial(disk) : null`)
  and withholds at `:251-254`.
- The write page no longer calls `labelSerial`: the import is gone and `grep` finds no
  `labelSerial` reference in `StorageWrite.tsx` at `98018c0`. The serial shown and compared is
  the `confirmSerial` result only.
- Backend cross-check: `backend/internal/storageinfo/identity.go` already separates the NVMe
  controller serial into its own kind `controller-serial` with scope `controller` (and the device
  serial into kind `serial`, scope `device`). The frontend's `scope !== 'controller'` is therefore
  a defensive extra on top of `kind === 'serial'`; either check alone would exclude the controller
  serial. The synthetic test node uses `kind: 'serial', scope: 'controller'`, which exercises the
  scope branch directly.
- Test: `frontend/app/src/storageWrite.test.ts` `is the one device serial, never a fallback`
  (ambiguous, blank, controller-scope, two distinct, same-from-two-sources cases), and
  `frontend/app/src/pages/StorageWrite.test.tsx` `withholds the write when the disk has no serial
  of its own to type` (both `PartitionWrite` and `Ext4Format`).

## Claim 2 — typed serial and sudo password are cleared: closed

- `frontend/app/src/pages/StorageWrite.tsx:67-70` `forget()` sets both `typed` and `password` to `''`.
- It is called in three places:
  - `:75` at the start of `doReview` (when a review starts),
  - `:154-155` in the Cancel button handler (on Cancel, together with `setPlan(null)`),
  - `:96-97` in the `finally` of `run` (after apply, success or failure, together with `setPlan(null)`).
- The "after apply" clearing already existed at the parent (`setTyped(''); setPassword('')` in the
  same `finally`); the new parts are clearing at review start and on Cancel.
- Test: `frontend/app/src/pages/StorageWrite.test.tsx` `forgets the typed serial and the sudo
  password on Cancel and on a new review`.

## Claim 3 — `validByIDPath` mirrors the helper's by-id rule: closed

- `frontend/app/src/storageWrite.ts:47-51`:
  - `p.length < 20 || p.length > 128` rejects length outside 20-128,
  - `p.includes('..') || p.includes('//')` rejects those substrings,
  - `return !wholeDisk || !p.includes('-part')` rejects a `-part` name for a whole disk,
  - plus `p.startsWith(BY_ID)` and the same `NAME` regex the helper uses.
- `frontend/app/src/storageWrite.ts:86-91` `writeTarget` now runs each by-id name through
  `validByIDPath(path(name), node === disk)` before choosing it.
- Backend cross-check `backend/internal/storageapply/grammar.go`:
  - `:17-20` `ValidByID`: `len(p) < 20 || len(p) > 128 || strings.Contains(p, "..") ||
    strings.Contains(p, "//")`, then the same `storageByID` regex (character-for-character the
    same as the frontend `NAME`, including the `/dev/disk/by-id/` prefix),
  - `:25-26` `ValidWholeDiskByID`: `ValidByID(p) && !strings.Contains(p, "-part")`.
  The length bounds, the `..`/`//` checks, and the whole-disk `-part` rule match exactly.
- Tests: `frontend/app/src/storageWrite.test.ts` `follows the helper by-id rule` and
  `writeTarget skips names the helper would refuse` (an over-128 `ata-…` name that ranks before
  `virtio-…` is skipped in favor of the valid name).

## Notes

- Five new regression tests were added (2 in `StorageWrite.test.tsx`, 3 in `storageWrite.test.ts`).
  I read each; by inspection each would fail with the fix reverted (the import-bearing tests would
  fail to compile, the `writeTarget` length test would pick the refused `ata-…` name, and the two
  component tests would observe the old fallback/persistence behavior).
- The tests were not executed: `node_modules` is absent and running Vitest would require an
  install, which is not permitted for this task. This is a read-only review.
- Read-only: only this new file is written. `deepseek-S2-vm.md`, `COUNCIL.md`, product code and the
  helper were not touched.

Files read at `98018c0`: `frontend/app/src/storageWrite.ts`, `frontend/app/src/storageWrite.test.ts`,
`frontend/app/src/pages/StorageWrite.tsx`, `frontend/app/src/pages/StorageWrite.test.tsx`, plus
`backend/internal/storageapply/grammar.go` and `backend/internal/storageinfo/identity.go` to
cross-check the helper rule and the controller-serial kind.
