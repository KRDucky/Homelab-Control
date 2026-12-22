# S2 page confirm at 4a0361e9

- **Reviewer:** SENTINEL. Read-only. This is not a grade, not a merge, and not a release.
- **Live model:** grok-4.7.
- **Code:** local `fix/S2-page-confirm` at `4a0361e9ba1d6c0dc487e6d4ef501b4c152e829f` (2026-12-22 06:37:41 UTC). Parent `fc791e7f15bb5ae493b72a3c50ef8b63a1a9a60e`. Subject: require fresh disk label confirmation for S2 writes. The commit is not pushed. Read from `/var/lib/openbot/OpenBot/Shared/worktrees/storage-S2-fix`. Nothing was committed there.
- **Diff:** five files, `frontend/app/src/pages/StorageWrite.tsx`, `StorageWrite.test.tsx`, `frontend/app/src/storageWrite.ts`, `storageWrite.test.ts`, and one sentence in `docs/adr/0019-storage-write-helper.md`. `driveSwap.ts` is not in the diff. Broker grammar files are not in the diff.
- **ADR 0019:** status line is still **Proposed**. This review does not accept it.

## Result

All three findings are **closed** on the Storage write page. No new confirmed defect. The broker grammar was not widened.

The implementer said six new cases failed before the change and passed after, in an in-memory TypeScript harness, and that Vitest was not run. That claim is not this review's evidence. The new tests were read. They were not executed.

## Findings

| Finding | Verdict | Where |
| --- | --- | --- |
| High. Offer a write only for exactly one unambiguous printed disk serial. Do not accept a persistent ID, a kernel name, or a controller serial. | Closed | `writeSerial` and both page gates |
| Medium. Cancel and every new review clear the typed serial and the sudo password. Submit stays disabled until the current serial is typed. A later review of the same target starts blank. | Closed | `clearReview` on cancel, at the start of review, and after apply |
| Low. Do not offer a by-id name the broker grammar rejects. Do not widen the broker. | Closed | Page filter matches `ValidByID` / `ValidWholeDiskByID`. `grammar.go` is unchanged |

### High, closed

The parent page asked for `labelSerial` (`driveSwap.ts` lines 13–17): the first non-ambiguous `kind === 'serial'`, otherwise `persistent_id`, otherwise the kernel name. It still rendered the review form when that fallback was all it had. `serialOf` took the first non-ambiguous serial and ignored a second one, a blank value, and `scope`.

`writeSerial` (`storageWrite.ts` lines 27–32) keeps only identifiers with `kind === 'serial'`. It returns nothing unless there is exactly one, it is not `ambiguous`, its `scope` is not `controller`, and the trimmed value is not empty. A persistent ID (`wwn`, `nvme-uuid`, `by-id`, and the other inventory kinds) is not `serial`. The kernel name is `node.name` and is not read. An NVMe controller serial is stored as kind `controller-serial` with scope `controller` (`backend/internal/storageinfo/identity.go` lines 34 and 152), so it is not a candidate even before the scope check.

`PartitionWrite` renders no review button when `writeSerial` is empty (`StorageWrite.tsx` lines 190–191). `Ext4Format` does the same (lines 220–231). A WWN by-id name can still satisfy `writeTarget`, and the page then withholds the button. The read test loops `missing`, `ambiguous`, `blank` (`'   '`), and `controller`, each with a WWN and a `persistent_id`, and expects no button on either write (`StorageWrite.test.tsx` lines 184–206).

`driveSwap.ts` still has the old fallback. This commit stops importing it into the write page. Drive swap was not part of the diff and was not re-reviewed.

### Medium, closed

The parent Cancel button only called `setPlan(null)`, so the typed serial and the sudo password stayed in component state. The next review of the same target used that same state. The parent cleared them only after an apply attempt.

`clearReview` now sets the plan, the typed serial, and the password to empty (`StorageWrite.tsx` lines 59–63). `doReview` calls it before the fetch (line 65). Cancel calls it (line 142). Apply calls it in `finally` (line 90). Both inputs are controlled (`value={typed}` line 125, `value={password}` line 132), so clearing the state clears the fields.

Submit is `disabled={!confirmed}` (line 139). `confirmed` is `!busy && typed.trim() === serial` (line 77). `run` returns immediately unless a plan exists and `confirmed` is true (line 79). The serial prop is the current `writeSerial` result. The review component key includes that serial (lines 195 and 240), so a different serial remounts blank. The same target does not remount; the blank start comes from `clearReview`, which runs on every review click. The read test types a serial and a password, cancels, reviews the same disk again, and expects both fields empty, the write button disabled after a password alone, and the button enabled only after `HCTESTA01` (`StorageWrite.test.tsx` lines 209–227).

### Low, closed

The parent name filter was `NAME` plus "whole disk" meaning "does not end in `-part` and one to three digits". That offered a whole-disk name containing `-part` elsewhere, such as `ata-x-partition_ABC`, and it did not apply the broker's 20..128 length or `..` checks.

The page filter (`storageWrite.ts` lines 69–73) now requires:

- full path length 20..128, using `'/dev/disk/by-id/'` (16 characters) plus the name
- the name does not contain `..`
- `NAME` matches
- a whole disk name does not contain `-part`
- a partition name ends in `-part` and one to three digits

`NAME` (lines 14–15) is the broker expression in `storageByID` (`backend/internal/storageapply/grammar.go` line 14) without the `/dev/disk/by-id/` prefix. A character-by-character compare of the two strings was equal. `NAME` allows only ASCII and no slash, so a name that passes it cannot contain `//`, and the path the page builds cannot contain `//` either. `ValidByID` (lines 17–21) rejects length outside 20..128, `..`, and `//`. `ValidWholeDiskByID` (lines 25–27) also rejects `-part`. The page is stricter for a partition node, because it requires a `-partN` suffix. It does not offer a name those two functions reject.

`grammar.go` has an empty diff against the parent. `ValidArgv` is unchanged. The ADR sentence (lines 156–157) says the page checks the typed disk label serial, and the broker still requires the token, the sudo step-up, and the action word. `api.ts` is not in the diff and still sends `confirm: ['partition']` or `confirm: ['format']`.

The read test expects the longest `ata-` name that lands on 128 characters to be offered, and expects one character over, `..`, `-partition`, and `//` to be refused (`storageWrite.test.ts` lines 129–138).

## Not a confirmed defect

The typed serial is still checked only in this page. A client that calls the API directly never types it. That matches the ADR sentence this commit added. The broker was not given a serial check, and its grammar was not opened up.

The label beside the box still shows the serial the person is asked to type. The parent page did the same. The three findings do not require the serial to be hidden.

`driveSwap.labelSerial` still falls back to a persistent ID or a kernel name. The write page no longer calls it.

## Not checked

Vitest was not run. No `npm install` and no build. No host disk and no `tank` pool were touched. Graphify was not installed. This is not a grade. A Grok review of a Codex change is not a second provider.

## Commands

`git diff fc791e7f15bb5ae493b72a3c50ef8b63a1a9a60e HEAD` for the five files, `git show` of the parent page and `storageWrite.ts`, and a read of `grammar.go`, `driveSwap.ts` lines 13–17, `storageinfo/identity.go` lines 33–34 and 151–152, and the new tests. A short Python compare reported the page `NAME` pattern equal to the broker by-id body. The docs worktree was clean at `e363e6945c1151872b1575f9e73b63bf958bd76b` before this file.
