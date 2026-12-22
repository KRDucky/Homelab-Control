# S4 XFS and Btrfs format at d2b71a1

- **Reviewer:** SENTINEL. Read-only. This is not a grade, not a merge, and not an approval.
- **Code:** `origin/feat/storage-s4-mkfs` at `d2b71a192aefdae179537f73ee72b46edc966cd1` (2026-12-22 14:14:02 UTC). Pull request #242 head. Parent `961e50cf1195181063e23f307b5238155594484d`. The tip changes only `docs/storage/COMPLETION-MATRIX.md` (6 lines). The helper text below is the same at the parent. The tip message names a VM run. That run was not used as evidence.
- **Read:** the format path in `grammar.go`, `plan.go`, `fsdetect.go`, `member.go`, `protocol.go`, `cmd/hc-storage-apply/run.go`, `guard_test.go`, and `packaging/common/homelab-control-storage-apply@.service`, plus the tests named below.
- **ADR 0019:** the status line at this commit is still **Proposed**. This note does not accept it.

## Result

| Claim | At d2b71a1 |
| --- | --- |
| 1. `fs.mkfs.xfs` and `fs.mkfs.btrfs` run as `mkfs.xfs -q -- <pinned fd>` and `mkfs.btrfs -q -- <pinned fd>`, with no `-f` | Closed |
| 2. Review refuses an XFS or Btrfs format when an ext4, XFS, or Btrfs signature is already present. An ext4 format may still overwrite, including a single-device Btrfs | Closed |
| 3. The syscall guard confines `mkfs.xfs` and `mkfs.btrfs`, not only `mkfs.ext4` | Closed |

## 1. Closed: the two format commands are quiet, pinned, and have no `-f`

`MkfsTool` maps `fs.mkfs.xfs` to `mkfs.xfs` and `fs.mkfs.btrfs` to `mkfs.btrfs` (`protocol.go` lines 36–39 and 160). Review builds `mkfsArgv`, which is `tool`, `-q`, `--`, and the by-id path (`grammar.go` line 39, `plan.go` lines 102–110). `ValidArgv` accepts a format command only when it has four fields, the tool is one of those three, the second field is `-q`, and the third is `--` (`grammar.go` line 68). `-f` does not match. `TestValidArgv` rejects `mkfs.xfs -f -- <by-id>` and `mkfs.btrfs -q -f -- <by-id>`.

`UsesDevice` is true for those tools (`grammar.go` line 81). Apply pins the disk and passes that file to `Run` (`plan.go` lines 255 and 261). The helper's `run` then replaces the last argument with `/dev/fd/3` and puts the pin on the child's fd 3 (`run.go` lines 49–51 and 63–66, `ExtraFiles` at line 81). `TestReviewPlansEachFormatKind` checks the planned argv for all three kinds.

## 2. Closed: XFS and Btrfs formats stop on an existing signature; ext4 may overwrite a single-device Btrfs

For `fs.mkfs.xfs` and `fs.mkfs.btrfs` only, review reads the three superblocks and refuses when any magic matches (`plan.go` lines 119–126). The magics are ext4 at 1 KiB (`0xEF53`), XFS at 0 (`XFSB`), and Btrfs at 64 KiB (`_BHRfS_M`) (`fsdetect.go` lines 39–60 and 94–108). A read error fails the review. `fs.mkfs.ext4` does not take that branch.

A single-device Btrfs is not a storage-stack member. The member read returns "multi-device Btrfs" only when the device count at 64 KiB plus `0x88` is not 1 (`member.go` lines 99–100). Count 1 returns no member, so the ext4 format gate does not refuse it. `TestMemberLabel` expects no member for one device and "multi-device Btrfs" for two devices and for a missing count. `TestXFSAndBtrfsRefuseAnExistingFilesystem` refuses both new kinds over an ext4 superblock and runs nothing, and it lets an ext4 format pass over an XFS superblock. The same `Signatures` loop is what sees a Btrfs magic.

## 3. Closed: both new tools sit inside the helper's guard

`TestUnusedStorageRootTemplateConfined` used to search for the text `mkfs.ext4`. It now rejects any non-test Go file outside a fixed list that matches `mkfs.ext4`, `mkfs.xfs`, `mkfs.btrfs`, and the other `mkfs.*` names in `mkfsNameRE` (`guard_test.go` lines 360–361 and 391–392). The helper still has one exec site, and that site checks `ValidArgv` (`run.go`). `TestStorageApplyHelperConfined` passed.

The unit's syscall filter is on the helper process, not on one binary name: `SystemCallFilter=@system-service` and `SystemCallFilter=~@mount @swap @reboot @module @obsolete @debug @cpu-emulation @clock` (`homelab-control-storage-apply@.service` lines 78–79), with `NoNewPrivileges=yes` (line 47). `ExecStart` has no `+`, so `mkfs.xfs` and `mkfs.btrfs` are children of that filter, as `mkfs.ext4` is. The comment on line 28 still says `mkfs.ext4` and does not name the new tools. The filter lines do not depend on that comment.

## Not checked

No host disk, no tank pool, no `mkfs`, no `mount`, and no `modprobe`. Graphify was not installed. The tip's VM counts were not used. This is not a grade. ADR 0019 stays Proposed.

## Commands

`git diff --stat 961e50cf d2b71a1` is `docs/storage/COMPLETION-MATRIX.md` only. `go test -count=1` of the six tests named above, from a detached checkout of `961e50cf`, with `GOPROXY=off` and `GOFLAGS=-mod=readonly`: `./internal/storageapply/` ok (0.010s) and `./internal/guard/` ok (0.026s). That checkout was removed. This worktree was created from `2ec9bea4f39e6fed1e828828ae78793c2e3e9759`.
