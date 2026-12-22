# C-3-1 pin at 30b5c5dd

- **Reviewer:** SENTINEL. Read-only. This is not a grade and not an approval.
- **Code:** `origin/feat/storage-c31-pin` at `30b5c5dd6fd343c356aa8bde9f1fddb396fa5287` (2026-12-22 07:31:09 UTC). Parent `1bd351614f54bdf1cb137924945b41ee3c84e0d9`. No pull request. Author KRDucky. The commit message also names Claude Opus 5.5 as co-author.
- **Earlier mark:** `695b60f` and `ce5630d` left three leftovers open: no file held across the command, a by-id name that can change before the tool opens it, and a process that only holds the disk open.
- **ADR 0019:** status line is still **Proposed**. This review does not accept it.

## Result

| Leftover | At 30b5c5dd |
| --- | --- |
| No file is held across the command | Closed |
| A by-id name can change before the tool opens the disk | Closed for the write |
| A process that only holds the disk open is invisible | Partly closed |

`CAP_SYS_PTRACE` is wider than the fd scan. The scan is bounded and fails closed when the bound is hit.

## Closed: the file is held

`Apply` pins after the fresh review and before the command, and closes the file only after the GPT read-back (`plan.go`: `host.Pin`, then `defer dev.Close()`, then `Run` for the write and again for `readBack`). The helper's `host` embeds `Disks`, so `Pin` is the real one (`backend/cmd/hc-storage-apply/main.go`).

`run` refuses a nil file. It checks the grammar on the original argv, then replaces the device argument with `/dev/fd/3` and puts the open file in `ExtraFiles`, which is the child's fd 3 (`run.go`). The parent opens that file with `O_CLOEXEC`. A separate regular-file program, not a disk, showed the child still receives fd 3 and can read it.

The tool also opens `/dev/fd/3` itself. The helper's own fd stays open across that. This leftover is closed.

## Closed: the by-id link is not what the tool opens

`Pin` opens the by-id path once. The open file's device number must equal the reviewed one, or the write is refused as `conflict` (`pin.go`, `fileRdev`). The command line the tool sees is `/dev/fd/3`, not the by-id path.

On a regular file, after the path was removed and a new file put in its place, both the inherited fd and a new `open("/dev/fd/3")` still saw the original file. `readlink` reported the deleted path. They did not see the replacement.

The installed tools, pointed at `/dev/fd/3` on that same kind of regular file, did not open the replacement path:

- `sfdisk` from util-linux 2.42.2 opened `/dev/fd/3` with `O_RDWR|O_EXCL` and stopped with "Invalid argument". It did not open the replacement.
- `mkfs.ext4` 1.47.4 (mke2fs 1.47.4) stat'd and opened `/dev/fd/3`. That open was `O_RDONLY`. The trace did not show `O_EXCL` on it. The program then stopped because the file size was zero. The ADR says mkfs.ext4 opens with `O_EXCL`. This trace did not reach a format, so that sentence is not confirmed here.

No host disk was used for those opens. The write no longer follows a by-id link that changes after the pin. This leftover is closed for these two binaries. A later build that canonicalizes `/dev/fd/3` and opens the resulting path would bring the race back. These two did not.

After the command, `Inspect` still uses the by-id path. A link that moves after the write can make that second look see a different disk. The ADR still reports an rdev change as `uncertain`. That is the outcome check, not the write.

## Partly closed: a plain open is no longer invisible

At pin time the helper now looks.

- `exclusiveProbe` reopens `/proc/self/fd/<n>` with `O_RDONLY|O_EXCL` and closes it. `EBUSY` refuses. Any other error refuses as unavailable. The exclusive fd is not kept, so this is a moment, not a hold across the command.
- `openers` walks `/proc/<pid>/fd` of every other numeric pid. The first process whose fd is a block device with the reviewed number, or a related number, is named and the write is refused. The helper skips its own pid.
- For a whole disk, related numbers are its partitions (`device.go`, `sortedKeys(parts)`, at most 256 or the read refuses). For a partition, related is only the parent disk. Sibling partitions are not in that list. The existing comment says sibling partitions do not count for the holder walk, and the pin list follows that.
- A process whose fd directory cannot be read refuses the write. A permission error on one fd does too. Other stat errors, including a file that disappeared mid-scan, are skipped.
- The fixture tests cover a wrong device number, a stubbed exclusive holder, a partition fd, a short-lived opener, the helper's own pid, an unreadable process, and `Apply` running nothing when `Pin` refuses. `fileRdev`, `rdevOf`, and `exclusiveProbe` are stubs in those tests. They do not open a disk. `go test -count=1 -run 'TestPin|TestApplyPinsTheDeviceForTheWrite'` reported `ok` in 0.003s.

What is still open, and the ADR says the first of these:

- A program that opens the disk after the last empty scan, before the tool opens `/dev/fd/3`, is not seen. The scan retries while a holder is present: up to four looks, with three waits of 300 ms (`openerRetries` is 3). Once a look finds nobody, `Pin` returns. It does not look again.
- The `O_EXCL` fd is closed before that return. A later non-exclusive open is not held off by the helper.
- The cross-namespace mount sentence is the ADR's account of what the kernel does with `O_EXCL`. The test replaces `exclusiveProbe` and does not show another mount namespace.

## The new capability is wider than the check

The unit adds `CAP_SYS_PTRACE` to both `CapabilityBoundingSet` and `AmbientCapabilities`, next to the existing `CAP_SYS_ADMIN`. The service runs as root with `NoNewPrivileges=yes`, so the ambient capability is usable.

The scan needs it so a root process can read another user's `/proc/<pid>/fd`. The same style of check is what lets a process open `/proc/<pid>/mem` and the other per-process files. The unit does not block `openat`.

What the filter does block, on this machine's systemd list:

- `@debug` is denied. That set includes `ptrace` and `pidfd_getfd`. The claim that the ptrace system call stays denied matches this list.
- `process_vm_readv` and `process_vm_writev` are in `@ipc`. They are not in `@system-service` (the allow list). The unit does not name `@ipc`.

`kcmp` is in `@system-service` and is not in the deny list. The capability is not limited to reading fd links. A compromised helper could use it for more than the scan. The unit comment and the ADR both say it is only for the fd scan. The capability setting is wider than that sentence.

## The scan is bounded

`maxScanProcs` is 65,536 and `maxScanFDs` is 1,048,576 (`pin.go`). Crossing either refuses the write and writes nothing. The retries stop after the fourth look. The partition list used for a whole disk refuses above 256. No test in `pin_test.go` reaches those ceilings. `TasksMax=16` limits the helper's own tasks. It does not limit how many host processes the scan reads.

## Not checked

No host disk and no `tank` pool. Graphify was not installed. The broker test doubles were not reviewed beyond the `Pin` and `Run` signatures. This is not a grade.

## Commands

`git fetch origin feat/storage-c31-pin`, `git show` of `pin.go` and `pin_test.go`, and `git diff 1bd351614 30b5c5dd` for `plan.go`, `device.go`, `run.go`, the helper unit, and ADR 0019. `systemd-analyze syscall-filter` for `@debug`, `@ipc`, and `@system-service`. A regular-file fd program, then `strace` of the installed `sfdisk` and `mkfs.ext4` against `/dev/fd/3` on a regular file. The docs worktree was clean at `ce5630d57135142e735b873474594c540b6c4a56` before this file.
