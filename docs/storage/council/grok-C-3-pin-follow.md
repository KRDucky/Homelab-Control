# C-3 pin follow-up at 1a3370d

- **Reviewer:** SENTINEL. Read-only. This is not a grade and not an approval.
- **Code:** `origin/feat/storage-c31-pin` at `1a3370d811c4fec7eb977c12b05fa5ce6c16cdd9` (2026-12-22 08:20:04 UTC). Parent `53944d94ea5da061d5cc974706059ec49dd55317` (2026-12-22 08:00:09 UTC). That parent is `30b5c5dd6fd343c356aa8bde9f1fddb396fa5287`, already read in `grok-C-3-pin.md`. No pull request. Author KRDucky. Both commit messages name Claude Opus 5.5 as co-author.
- **Diff from the earlier reading:** five files. `pin.go`, `plan.go`, and `run.go` are unchanged.
- **ADR 0019:** status line is still **Proposed**. This note does not accept it.

## Result

| Commit | Claim at 1a3370d |
| --- | --- |
| `53944d94` adds `CAP_DAC_READ_SEARCH` | Partial |
| `1a3370d` recovery for a refusal before exec | Closed |

`CAP_DAC_READ_SEARCH` is wider than listing `/proc/<pid>/fd`. The sentence that the capabilities are used only for this scan does not match the unit.

The new recovery replaces the generic partial-format text only when the helper result has `Refused` set. A lost helper result, a command that ran, and an uncertain read-back still get the generic text.

## Partial: 53944d94

What is in the tree at `1a3370d`:

- The unit sets both `CapabilityBoundingSet` and `AmbientCapabilities` to `CAP_SYS_ADMIN CAP_SYS_PTRACE CAP_DAC_READ_SEARCH` (`packaging/common/homelab-control-storage-apply@.service`).
- `TestStorageApplyHelperConfined` requires those two lines (`guard_test.go` lines 913–914) and still requires `~@debug`, `NoNewPrivileges=yes`, `DevicePolicy=closed`, `PrivateNetwork=yes`, and `ProtectSystem=strict`.
- `openers` still refuses with "could not check the open files of process N" when `ReadDir` of `/proc/<pid>/fd` fails, and again when one fd returns a permission error (`pin.go` lines 137 and 145).
- On this host, `/proc/self/fd` is mode 500 and owned by the process user, and `/proc/1/fd` is mode 500 and owned by root. That matches the mode and owner sentence on this kernel.

What stays open is only the commit message and the ADR. No VM was run for this note.

- Debian 13 and Ubuntu 26.04 refused every write with that message.
- Under the unit sandbox, both capabilities made all 453 open files readable, and `CAP_DAC_READ_SEARCH` alone left 449 refused.
- The ADR adds a measurement the commit message does not state: with neither capability, the fd directories of every non-root process were refused (ADR lines 144–147).

## The capability is wider than the scan

`capabilities(7)` on this host gives `CAP_DAC_READ_SEARCH` three effects. It bypasses file read checks and directory read and execute checks. It allows `open_by_handle_at`. It allows `linkat` with `AT_EMPTY_PATH`. Listing `/proc/<pid>/fd` is one use of the first effect. The capability is not limited to that directory.

The unit puts it in the bounding set and the ambient set for the whole service. Nothing in the unit drops it after `openers` returns. The comment above those lines, the guard comment at line 911, and ADR lines 42–43 and 147 say the two capabilities are used only to read fd links. That is an intent sentence. The kernel and the filter do not enforce it.

`ProtectHome=yes`, `ProtectSystem=strict`, and `InaccessiblePaths` hide or freeze some paths. A file that is still visible and mode-restricted can still be read. `ProtectSystem=strict` keeps the tree read-only apart from the runtime directory. It does not make this capability an fd-link check.

The syscall filter is unchanged from `30b5c5dd`. On this machine, `@system-service` includes `name_to_handle_at` and `kcmp`. It does not include `open_by_handle_at` or `linkat`, so those two extra powers sit outside the allow list. The read and directory-search bypass is ordinary `open` and directory listing, which the filter leaves in place. `~@debug` is still on the deny line.

## Closed: 1a3370d

`refusedRecovery` is "Nothing ran, so nothing was changed. Deal with what the message names, then review a new plan." (`storageapply.go` lines 137–138).

`apply` uses it in one branch. `out.Refused != ""` sets outcome `failed`, the message "Nothing was " plus the verb plus the refusal, and `Recovery` to that one sentence (lines 192–198).

The other two branches leave `Recovery` empty. Lines 209–210 then copy `w.recovery` when the outcome is anything other than `succeeded` and `Recovery` is still empty:

- A missing helper result is `uncertain`, with "The command may have run."
- The default copies the helper outcome. A failed or uncertain command still receives `w.recovery`.

For ext4, the first generic line is "Do not retry blindly. The disk may be partially formatted. Inspect it, then review a new plan." For a partition write it is "Do not retry blindly. The partition table may be partial. Inspect the disk, then review a new plan." Those lines remain for every journaled failure whose helper result did not set `Refused`.

At this commit the helper sets `Refused` only before `Run`. `Apply` returns it for a bad request, a review error, a digest mismatch, and a pin error (`plan.go` lines 202–214). `host.Run` is line 218. After that the result sets `Outcome` and `Message` and leaves `Refused` empty. `Handle` also returns `Refused` for the write lock and for an unsupported mode, before `Apply`. The protocol comment says an apply that refused ran nothing. The broker trusts `Refused`. At this commit the helper matches that comment.

Failures before the intent return a broker error. A bad token, a busy lock, a review error, a digest conflict, and a journal intent failure do not use this journaled recovery.

`TestApplyRefusalSaysNothingRan` sets `pinErr` to a pin-refusal sentence. When `pinErr` is set, `Pin` returns that error and does not open `os.DevNull` (`storageapply_test.go` lines 69–73 and 533–549). The test expects outcome `failed`, the new sentence as the only recovery line, and `ran() == 0`. It does not open a disk. `go test -count=1 -run 'TestApplyRefusalSaysNothingRan$' ./internal/broker/ops/` reported `ok` in 0.006s from a detached checkout of `1a3370d`. That checkout was removed. The test comment cites "VM finding 53944d94". That SHA is the capability commit. The recovery story is the message of `1a3370d`.

## Commit-message story, not checked

No VM was run for this note. These sentences are the authors' account.

- `53944d94`: on Debian 13 and Ubuntu 26.04 every write was refused with "could not check the open files of process N". A sandbox measurement with both capabilities read all 453 open files. With `CAP_DAC_READ_SEARCH` alone, 449 were refused.
- `1a3370d`: a Debian VM pin refused correctly for another user's sleep and for a mount in another namespace, and the journaled failure still carried the old recovery text.

## Not checked

No host disk and no tank pool. Graphify was not installed. The 453 and 449 counts were not re-measured. This is not a grade. ADR 0019 stays Proposed.

## Commands

`git diff --stat 30b5c5dd 1a3370d` (five files). `git show` of the unit, ADR 0019, `storageapply.go`, `plan.go`, `pin.go`, and the broker test. `stat` of `/proc/self/fd` and `/proc/1/fd`. `man capabilities` for `CAP_DAC_READ_SEARCH`. `systemd-analyze syscall-filter @system-service`. The refusal test from a detached checkout of `1a3370d`, then that checkout was removed. The docs worktree was clean at `2c431345c6e8cdd0e25fc32b6f8315f85d242a4e` before this file.
