# DeepSeek read-only check: S2 VM findings in the council log

- **Agent:** ANALYST / DeepSeek (task S2-vm)
- **Checked commit (council log):** `1bd351614f54bdf1cb137924945b41ee3c84e0d9` on `origin/feat/storage-s2-wire`
- **Page code reviewed at:** `f6aeda6d6641970ecce5a9288b6e00b90be9de77` (parent; the page files are identical at `1bd3516`, which only edits `docs/storage/COUNCIL.md`)
- **Fixing commits:** `56dc0d7f1b1a022c3c8ad7ec54100ed454f9ea8e` (finding 1), `f6aeda6d6641970ecce5a9288b6e00b90be9de77` (findings 2 and 3)
- **Verdict:** all three page claims in the council log are **closed** at this code.

## Claim 1 — rate-limited probe after a write: closed

The log says the post-write probe was refused as rate-limited (the broker allows one
probe per 30 s) and the page kept showing the disk without partitions. Commit
`56dc0d7` claims the page now waits and retries, and a finished write no longer
offers its review button again.

- `frontend/app/src/storageWrite.ts:109` adds `retryRateLimited`: while a call is
  refused with HTTP 429, it waits and retries up to `retries` more times.
- `frontend/app/src/pages/Storage.tsx:29-30` sets `PROBE_RETRY_MS = 10_000` and
  `PROBE_RETRIES = 5` (up to ~50 s, past the 30 s interval).
- `Storage.tsx:69-77` runs the probe through `retryRateLimited` and shows a
  "Waiting for the storage probe to run again…" message while it does.
- `Storage.tsx:94` `afterWrite` calls `probe(true, PROBE_RETRIES)` when the
  `storage.probe` scope is present, else reloads.
- `frontend/app/src/pages/StorageWrite.tsx:96` renders the review button only when
  `!plan && outcome?.outcome !== 'succeeded'`, so a succeeded write is not offered
  again.
- Tests: `storageWrite.test.ts` `describe('retryRateLimited')` (waits through the
  limit; gives up after the retries and does not retry non-429), and
  `StorageWrite.test.tsx:98-99` asserts the finished-write review button is absent.

## Claim 2 — selection lost after the post-write probe: closed

The log says the selection was cleared because it is tied to its snapshot. Commit
`f6aeda6` claims the selection now moves to the new snapshot when the node is
still there.

- `frontend/app/src/storageWrite.ts:127` adds `carrySelection(selected, next)`:
  returns `{ id, at: next.collected_at }` when the selected node id is still in
  `next.graph.nodes`, otherwise `null`.
- `frontend/app/src/pages/Storage.tsx:78` changes the probe to
  `setSelected((s) => (keepSelection ? carrySelection(s, result) : null))`, so an
  after-write probe carries the selection onto the new snapshot instead of clearing it.
- The id match uses the kernel block device number, which a partition write or
  ext4 format does not change.
- Tests: `storageWrite.test.ts` `describe('carrySelection')` (moves to the new
  snapshot when the node remains; drops when the node is gone or nothing was selected).

## Claim 3 — 403 refusal showed generic page text: closed

The log says a refusal (including a wrong sudo password) showed the generic
page-permission wording for 403. Commit `f6aeda6` claims the write flow now shows
the server's message.

- `frontend/app/src/pages/StorageWrite.tsx:56-61` `fail()` now branches: 401 still
  calls `onUnauthorized()` (session step-up), but every other `ApiError` (including
  403) does `setError(e.message)`, and only non-`ApiError` values fall back to
  `explain()`.
- `frontend/app/src/useData.ts:141` is the source of the old generic text —
  `explain()` maps status 403 to "Your account does not have permission to view
  this page.", which was what hid the server's refusal.
- `frontend/app/src/api.ts:104-123` `request()` throws `ApiError(status, code,
  message, ...)` with `message` from the response body, so `e.message` is the
  server's wording; `stepUp`/`applyPartitionWrite`/`applyExt4Format` all go through it.
- Test: `StorageWrite.test.tsx:114` now asserts the exact server message
  ("The disk changed since the review.") appears in the alert.

## Notes

- The write flow still imports and calls `labelSerial` from `../driveSwap`
  (`StorageWrite.tsx:15,195,237`). Noted only; this is outside the three claims and
  relates to local commit `4a0361e9`, which is not on this branch and was not reviewed.
- Helper identity code (read-back and shared-identity refusal) was not reviewed.
- Read-only review: the frontend tests were not executed because `node_modules` is
  absent and running Vitest would require an install (not permitted here). All
  findings above are from reading the diffs and the page code at `f6aeda6`.

Sources checked: `56dc0d7`, `f6aeda6`, `1bd3516`; files
`frontend/app/src/pages/Storage.tsx`, `frontend/app/src/pages/StorageWrite.tsx`,
`frontend/app/src/pages/StorageWrite.test.tsx`, `frontend/app/src/storageWrite.ts`,
`frontend/app/src/storageWrite.test.ts` (plus `api.ts` and `useData.ts` for the
error-path evidence).
