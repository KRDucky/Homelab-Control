# INSPECTOR grade: S2 (Storage page fresh disk-label confirmation)

- **Agent:** INSPECTOR (DeepSeek, deepseek-v4-pro). Live model confirmed at grading time.
- **Task:** S2 only. Codex wrote the fix. SENTINEL (Grok) reviewed it at `ea67e84` (note `grok-S2-fix.md`); that note is not proof and was not copied. DeepSeek has no earlier S2 report.
- **Graded revision:** `4a0361e9ba1d6c0dc487e6d4ef501b4c152e829f`
- **Parent:** `fc791e7f15bb5ae493b72a3c50ef8b63a1a9a60e`
- **Branch:** `fix/S2-page-confirm` (local, not pushed, no pull request). Read from `/var/lib/openbot/OpenBot/Shared/worktrees/storage-S2-fix`; nothing committed there.
- **Diff:** five files only — `frontend/app/src/pages/StorageWrite.tsx`, `StorageWrite.test.tsx`, `frontend/app/src/storageWrite.ts`, `storageWrite.test.ts`, and one sentence in `docs/adr/0019-storage-write-helper.md`. `driveSwap.ts` and the broker grammar are not in the diff.
- **ADR 0019:** status stays **Proposed**. This grade does not accept it.

## Verdict

**90/100, band A-. The score fails the high-risk bar of 95.** This page starts a disk partition write and an ext4 format, so 95 applies.

**The grade fails regardless of the number because two mandatory gates are not met for `4a0361e9`:** there is no Graphify index for this SHA, and no disposable Debian or Ubuntu VM report exists for this SHA.

No confirmed defect in the code. No remediation of the source files.

## Rubric

| Line | Points | What was checked |
|---|---|---|
| Functional correctness | 23/25 | The three findings are closed. `writeSerial` requires exactly one unambiguous, device-scoped, non-blank `serial`; `clearReview` empties plan, typed serial, and password; the by-id filter now enforces the broker's 20..128 length, `..`, and `-part` exclusions. I reproduced the pure logic with a 23-assertion harness against the real transpiled code (all pass). Two points withheld: the React component behavior was verified by reading only, not executed (Vitest and Testing Library are not installed, and installs are forbidden). |
| Security and data integrity | 23/25 | Every change is fail-closed: a write is refused rather than offered on a missing, ambiguous, blank, or controller serial, and a stale confirmation is cleared. No new privilege, no widened broker grammar, no data-loss path. Two points withheld: the typed-serial confirmation is checked only in this page (a direct API caller never types it, by the ADR design), and the broker still re-checks identity server-side so the page is not the security boundary. |
| Testing and evidence | 16/20 | Six new test cases target the exact findings and their assertions match the code (I verified them against the real source). My own harness passed 23/23 on the transpiled real file, and `go test -count=1 ./internal/storageapply/` passes. Four points withheld: Vitest was not run (node_modules absent, `npm install` forbidden), and no Graphify index or disposable-VM evidence exists for this SHA. |
| Architecture and maintainability | 9/10 | Focused change: one exported helper (`writeSerial`), one `clearReview` consolidation, one filter that mirrors the broker. One point withheld for a defensive but currently-dead check: `scope === 'controller'` cannot fire because the inventory stores a controller serial as kind `controller-serial`, already excluded by the `kind === 'serial'` filter. |
| Performance and resource efficiency | 10/10 | Pure frontend logic over a handful of identifiers; no I/O, no allocation growth, no timers. Nothing to measure. |
| Documentation | 4/5 | The ADR sentence now states the page checks the typed disk-label serial while the broker requires the token, sudo step-up, and action word; `writeSerial` and the filter carry clear comments. One point withheld: the residuals (client-side-only confirmation; a WWN-only disk with no serial is refused; the whole-disk `-part` exclusion is stricter than the broker's `mkfs.ext4` path) are not enumerated as limitations. |
| Scope compliance | 5/5 | Exactly the five files; `driveSwap.ts` and `grammar.go` are untouched, and the broker was not widened. |

## Gates

| Gate | Result |
|---|---|
| High-risk bar of 95 | Fail (90) |
| Graphify for `4a0361e9` | Fail. Not installed; no index for this SHA. A parent index is not a pass. |
| Disposable Debian/Ubuntu VM for `4a0361e9` | Fail. No report exists for this SHA; none was started (host disks and the `tank` pool were not touched). |
| Required tests | Pass (none failing). The new tests were read; their logic was reproduced with a 23-assertion harness on the real transpiled code. Vitest itself was not executed (not installed, installs forbidden). Broker `storageapply` tests pass. |
| Rejection gates (high/critical security defect, data-loss path, fabricated results) | Pass. None found. |

## Checked behavior

- `writeSerial` keeps only `kind === 'serial'`, returns nothing unless there is exactly one, it is not `ambiguous`, its `scope` is not `controller`, and the trimmed value is non-empty. It never falls back to `persistent_id` or `name` (the old `labelSerial` fallback), and a persistent ID (`wwn`, `nvme-uuid`, `by-id`) is not a candidate. Both `PartitionWrite` and `Ext4Format` withhold the review button when `writeSerial` is empty.
- `clearReview` empties plan, typed serial, and password; it runs at the start of every review, on Cancel, and in the `finally` of apply. Submit is `disabled={!confirmed}` where `confirmed = !busy && typed.trim() === serial`, and `run` returns early unless a plan exists and `confirmed` is true.
- The by-id filter mirrors `storageapply.ValidByID`/`ValidWholeDiskByID`: full path length 20..128, no `..`, `NAME` matches, whole-disk names may not contain `-part`, partition names must end in `-part[1-9][0-9]{0,2}`. `grammar.go` has an empty diff against the parent.

## Confirmed defects

None.

## Residuals (re-checked in source, not new defects)

- **Client-side-only confirmation:** the typed serial gates only the page. A direct API caller can skip it; the broker still re-checks the by-id path against the persist identity and the helper re-inspects the device before writing. Matches the ADR sentence this commit adds.
- **WWN-only disk refused:** a whole disk whose only identity is a WWN (no device serial) is withheld by the page, although the broker would accept a `wwn` identity. This is fail-closed and follows the ADR design that the page confirms against the printed label serial.
- **Whole-disk `-part` exclusion is stricter than `mkfs.ext4`:** `!name.includes('-part')` matches the broker's `ValidWholeDiskByID` (GPT write) but is stricter than `ValidByID` (used by `mkfs.ext4`), so a disk whose by-id name contains the substring `-part` (not as a `-partN` suffix) is refused for a whole-disk format. Fail-closed.

## Commands run (uid 992, GOPROXY=off, umask 0022)

- `git diff fc791e7f15bb5ae493b72a3c50ef8b63a1a9a60e HEAD` — five files.
- `tsc --ignoreConfig storageWrite.ts --outDir /tmp/s2-out --module esnext --target es2022 --moduleResolution bundler --skipLibCheck --esModuleInterop` — transpiled cleanly, no type errors.
- `node /tmp/s2-harness.mjs` — 23 passed, 0 failed (writeSerial ×8, writeTarget ×15, against the transpiled real file).
- `GOPROXY=off go test -count=1 ./internal/storageapply/` — `ok` in 0.138s.
