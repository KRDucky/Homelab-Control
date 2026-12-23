# DeepSeek read-only check: S2 findings r2

- **Agent:** ANALYST / DeepSeek (task S2-findings-r2)
- **Checked commit:** `01a6dfe7228a2cc6c6866d1f17e3a16ae2a91add` on `origin/fix/storage-s2-review`
  (PR 243), parent `8f30a68aed29d45d03ed011680c5bdfec6fbffbc`. Not on main (`aac08377`) or the pin/
  mount/LVM/mkfs tips. The commit says the identity rule is ported from PR 239, which is not an
  ancestor here; read only `01a6dfe`.
- **Verdict:** all five claims are **present**. Findings are from reading the code and running the
  backend tests, not from the commit message. The "Independent review of S2 part 1, round 2 (Codex)"
  note is a review response, not a grade; the 81 in the subject is a Codex note, not a grade of
  `01a6dfe` or `8f30a68`.

## Claim 1 — exit 0 is success only while the disk still reports the reviewed identity, no other disk reports it, and a partition keeps its extent: present

`backend/internal/storageapply/plan.go`:

- `:114` review stores `p.key = key` and `p.extent = fact.Extent`.
- `:236` `classify` computes `ours := same && slices.Contains(after.Identities, p.key) && !shared &&
  after.Extent == p.extent`, where `shared` is `after.Shared[p.key]` (no other disk reports the
  identity) and `same` also requires `after.Rdev == p.facts.Rdev`.
- `:246` `case !ours && exit == 0:` -> `OutcomeUncertain`; `:248` `case !ours:` -> `OutcomeUncertain`.
  The success classification is only reached when `ours` is true.

Test `TestExitZeroNeedsTheReviewedIdentity`.

## Claim 2 — one partition grammar (`-part` + 1-999, no leading zero); `-part0`/`-part01` refused in ValidByID, the helper, the broker and the frontend filter: present

- `backend/internal/storageapply/grammar.go`: `:24` `PartSuffix = -part([1-9][0-9]{0,2})$`;
  `:20` `anyPartSuffix = -part[0-9]+$`; `:31` `ValidByID` returns false when a path has any part
  suffix that is not the canonical one.
- `backend/internal/storageapply/device.go`: `:92` `partSuffix = PartSuffix`; `:165` the helper's
  `matchesName` refuses `-part0`/`-part01` before it could be read as a whole disk.
- `backend/internal/broker/ops/ext4format.go:63` `ext4PartSuffix = ^-part[1-9][0-9]{0,2}$`.
- `frontend/app/src/storageWrite.ts`: `:18` `PART`, `:17` `ANY_PART`; the `NAME` regex now ends
  `(-part[1-9][0-9]{0,2})?`, and `writeTarget` filters a disk by `!ANY_PART` and a partition by
  `PART`.

Tests `TestValidByIDPartitionSuffix`, `TestExt4IdentityAgrees` (backend), `storageWrite.test.ts`
"never offers a noncanonical partition suffix".

## Claim 3 — the page accepts an apply answer only as a complete outcome; a cut-off/empty/unknown answer is uncertain: present

`frontend/app/src/storageWrite.ts:149-156` `checkedOutcome` returns null unless the body is an object
whose `outcome` is one of `succeeded`/`failed`/`uncertain` and whose `message` is a string (and
`recovery`, if present, is an array of strings). `frontend/app/src/pages/StorageWrite.tsx:125-132`:
`const got = checkedOutcome(...)`; a null answer -> `setUnknown("...empty or incomplete...")`.

Tests in `StorageWrite.test.tsx`: "a 200 answer is cut off", "the answer is empty", "the outcome is
unknown" all assert `/empty or incomplete/`.

## Claim 4 — an explicit uncertain outcome and every unknown result set one per-disk session-storage gate; banner reports the refresh state; no new review until checked: present

- `frontend/app/src/storageWrite.ts`: `:168` `GATE = 'hc.storage.uncertain.'`; `:177` `uncertainWrite`
  reads `sessionStorage` (with a `Map` fallback); `:185` `setUncertainWrite` writes/removes it.
- `frontend/app/src/pages/StorageWrite.tsx`: `:73` the gate is read on mount
  (`useState(() => uncertainWrite(gate))`), keyed per disk (`gate={disk.id}` for partition,
  `disk?.id ?? node.id` for format), so it survives redraws, disk reselection and reload. `:127/:131/
  :140` set the gate on an incomplete answer, an explicit `uncertain` outcome, or a lost answer.
- `:161-165` the banner states the refresh state: "being read again" (pending), "has been read again"
  (done), "failed; probe it again" (failed), "Read the storage view again" (unknown).
- `:181` the review button only renders when `!plan && !unknown && ...`, so no new review of that disk
  until "I have checked the disk" (`:173` `setUnknown(null)`).

Tests in `StorageWrite.test.tsx`: "keeps an uncertain write across a new form for the same disk"
(another proposal, another disk and back, and formatting the same disk).

## Claim 5 — the outcome_unknown test uses the real flat envelope and asserts the server's recovery text; a plain 502 is separate: present

`frontend/app/src/pages/StorageWrite.test.tsx`:

- `:190` `recovery = 'The privileged helper did not return a result. Check the disk.'`; `:196` the
  "helper loses the result" case replies with the flat envelope
  `json({ error: 'outcome_unknown', message: recovery }, 502)` and `:197` asserts
  `/did not return a result\. Check the disk\./` (the server's recovery text).
- `:270` `it('reports an uncertain write on a plain 502')` is a separate case using
  `{ error: 'broker_unavailable', message: 'Broker down.' }`, asserting `/no answer came back/` and
  that "Broker down." is not shown.

## Evidence

Ran (non-root, `GOPROXY=off`, `umask 0022`, fixtures only, no host disk):

```
cd backend && umask 0022 && GOPROXY=off go test -count=1 ./internal/storageapply/ ./internal/broker/ops/
```

Result: both packages `ok`. The backend regression tests pass, including
`TestExitZeroNeedsTheReviewedIdentity`, `TestValidByIDPartitionSuffix`, and `TestExt4IdentityAgrees`.

The frontend Vitest tests (`StorageWrite.test.tsx`, `storageWrite.test.ts`) could not be run: the
frontend `node_modules` are absent and installing them is not permitted here. Their claims were
verified by reading the source and test code instead.

Read-only; only this new file is written. `COUNCIL.md` and product code are untouched.
