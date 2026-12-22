# C-3-1 after ec7afc46: a missing designator

- **Reviewer:** SENTINEL. Read-only. This is not a grade and not an approval.
- **Code:** `origin/feat/storage-s2-wire` at `f6aeda6d6641970ecce5a9288b6e00b90be9de77` (2026-12-22 06:38:39 UTC). No pull request.
- **Identity change:** `ec7afc461cec324cdb0f3385832237d8911db7b5` (2026-12-22 04:26:00 UTC), parent `fc791e7f15bb5ae493b72a3c50ef8b63a1a9a60e`. Author KRDucky. The commit message also names Claude Opus 5.5 as co-author. Subject: a missing identity designator is no identity, not a refusal.
- **Later commits on the same tip:** `56dc0d7f1b1a022c3c8ad7ec54100ed454f9ea8e` and `f6aeda6d6641970ecce5a9288b6e00b90be9de77` do not change `identity.go` or `identity_test.go`. The Storage page was not reviewed. The local commit `4a0361e9` was not reviewed.
- **Earlier mark:** `695b60f183d5917b5de280a841baab4e79ae0072` called C-3-1 partly closed at `fc791e7`.
- **ADR 0019:** the status line at this tip is still **Proposed**. The ADR file has an empty diff from `fc791e7` to `f6aeda6`. This review does not accept it.

## Result

The closed part of C-3-1 **stays closed**. It does not reopen.

The sentence in `695b60f` does **not** still hold in full. A missing file is still empty. `EINVAL`, `ENXIO`, and `ENODATA` are now empty too. Any other read error still refuses.

A disk that does not report the reviewed identity still cannot pass.

## What changed

`optionalText` used to treat only `fs.ErrNotExist` as an empty attribute. `noDesignator` (`identity.go` lines 156–158) now does the same for `syscall.EINVAL`, `syscall.ENXIO`, and `syscall.ENODATA`. The comment names the case: a SCSI disk with no WWN reads `device/wwid` as `EINVAL`.

`readText` returns the open error unchanged (`device.go` lines 412–416). `os.OpenFile` wraps that errno in a path error, and `errors.Is` sees it. A directory is not one of those errnos: `readText` returns its own "not a regular file" error (lines 422–423), and `optionalText` still refuses.

`diskIdentities` (lines 73–96) still returns that error to the caller. An empty read is not stored. `wwidKey("")` is `""`, and `add` skips an empty key and a key that ends in `:`. A blank serial is not added. An empty VPD page does not yield a serial.

`otherIdentities` still stops the scan when `diskIdentities` returns an error (lines 119–121). The only message change there is the `/sys/block` list failure, from "the list of disks" to "list (/sys/block)". That failure still refuses.

`plan.go` and `device.go` have an empty diff from `fc791e7` to `f6aeda6`. `Inspect` still stores `diskIdentities` and `otherIdentities` and returns their errors (`device.go` lines 138–142). `review` still refuses when the reviewed key is not in that list (plan.go lines 105–108) and when another disk is recorded for the same key (lines 109–111). `Apply` still calls `review` before the command (plan.go line 198). An empty identity list fails the first of those checks.

## The old sentence

| Read result | At fc791e7 | At f6aeda6 |
| --- | --- | --- |
| File missing | Empty, not a refusal | Empty, not a refusal |
| EINVAL, ENXIO, ENODATA | Refusal | Empty, not a refusal |
| Any other error, including EIO, EACCES, ELOOP, and a directory | Refusal | Refusal, and the message names the attribute |

A write that used to stop because an unused attribute returned one of those three errnos can now continue, but only when some other attribute on that disk actually contains the reviewed identity. That is the narrowing. It does not let a disk through when the reviewed identity is absent.

## Confirmed still refused

- The reviewed key is not among the identities read back, including when every identity read is a missing file or one of those three errnos.
- Another disk's `diskIdentities` returns a real error other than those three. The scan stops and `Inspect` returns the error.
- Another disk reports the same key through a read that succeeds. `Shared` still refuses.

## Not a confirmed reopen

If another disk held the same identity only behind a read that returns `EINVAL`, `ENXIO`, or `ENODATA`, that copy would not be counted, and the shared-identity refusal would not see it. The code treats those three as "no such designator", which is what the commit states for a SCSI disk with no WWN. These files do not show a present designator coming back as one of those errnos. That miss is not a confirmed defect.

The three residuals from `695b60f` are untouched: no file descriptor is held across the command, a by-id name can still change after the check, and a process that only holds the disk open is still invisible. This diff does not close them.

## Tests

Read, then run, as non-root, from a detached checkout of `f6aeda6` that was removed afterward. No module download. No host disk and no `tank` pool.

`go test -count=1 -run 'TestOptionalTextTreatsNoDesignatorAsNoIdentity|TestNoDesignator' ./internal/storageapply/`

Result: `ok homelab-control/backend/internal/storageapply 0.003s`.

`TestNoDesignator` expects `ENOENT`, `EINVAL`, `ENXIO`, and `ENODATA` to count as no designator, and `EIO`, `EACCES`, and `ELOOP` to refuse. `TestOptionalTextTreatsNoDesignatorAsNoIdentity` expects a missing `serial` file to be empty and a directory at `device/wwid` to refuse. Neither test opens a live disk.

## Not checked

The rest of the package was not run. Graphify was not installed. The Storage page was not read. `docs/storage/COMPLETION-MATRIX.md` is also in `ec7afc46` and was not reviewed. This is not a grade.

## Commands

`git fetch origin feat/storage-s2-wire`, `git diff fc791e7 ec7afc46` for the two identity files, `git show f6aeda6` of `identity.go`, and `git diff --stat` showing `plan.go` and `device.go` unchanged from `fc791e7` to `f6aeda6`. The docs worktree was clean at `695b60f183d5917b5de280a841baab4e79ae0072` before this file.
