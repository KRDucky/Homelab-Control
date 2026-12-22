# INSPECTOR grade: S1 (storage write helper `hc-storage-apply`)

- **Agent:** INSPECTOR (DeepSeek, deepseek-v4-pro)
- **Task:** C-5 / S1 only. Claude wrote the implementation and PR #236. SENTINEL (Grok) reviewed the code at this SHA; QUARTERMASTER (Codex) reconciled packaging. This grade is independent of those notes.
- **Graded revision:** `79aca17096c0c5f9d0dfbb756a2006fce1575637`
- **Parent:** `6a1b0f1c14a2b5380c8199c63d3e828896cb6226`
- **Base main:** `6b080baf539893fb1a68ea19562a50dd769f6093`
- **Branch:** `feat/storage-s1-write-helper` (PR #236)
- **Head vs parent:** only `docs/storage/COMPLETION-MATRIX.md`, `docs/storage/COUNCIL.md`, and two 403 lines in `schemas/openapi/homelab-control.v1.yaml`. The code is in the earlier commits `bc983925`, `efd8e0cf`, `17df0d49`, `6a1b0f1c` on the branch.

## Verdict

**88/100, band B+. The score fails the high-risk bar of 95.** This is a storage write, so 95 applies.

**The grade fails regardless of the number because two mandatory gates are not met for `79aca170`:** there is no Graphify index for this SHA, and the disposable Debian 13 / Ubuntu 26.04.1 VM evidence is not verifiable on this machine.

No confirmed defect in the code. No remediation of the Go files.

## Rubric

| Line | Points | What was checked |
|---|---|---|
| Functional correctness | 23/25 | Digest binds kind, identity, by-id path, rdev, extent, and (for GPT) sector/size/script. Apply re-reviews inside the host write lock; GPT is read back with `sfdisk --json`. Two points withheld: I could not run real `sfdisk`/`mkfs.ext4` (VM evidence is not accessible here), and the helper's identity "observation" is self-referential (see limits). |
| Security and data integrity | 23/25 | Single exec site (`cmd/hc-storage-apply/run.go`), closed three-form argv grammar, `SecureToolPath` (root-owned, not writable), fixed env, capped output, no network, `DevicePolicy=closed` (sd/blkext/virtblk rw, dm ro), `CAP_SYS_ADMIN` only, `ProtectSystem=strict`. Labels for ZFS/LVM2/md/Btrfs are read from the device; a partition inherits its parent disk's state. Two points withheld for the accepted TOCTOU residual (no fd held across exec) and the serial not being read back. |
| Testing and evidence | 16/20 | Race tests pass on every changed package; guard test pins the unit and one-exec-site rule. Four points withheld for the missing Graphify index and the unverifiable VM evidence, both mandatory gates. |
| Architecture and maintainability | 9/10 | Clean split: pure planner (`internal/storageapply`, no I/O), single-exec helper command, broker op with no device access. ADR 0019 matches the code. One point withheld because the phase-machine `ObservedDigest` is fed the same digest as `IdentityDigest`, so the identity observation is a no-op. |
| Performance and resource efficiency | 9/10 | One-shot helper, no persistent daemon; stdout/stderr capped; per-command budgets; `MemoryMax=256M`, `TasksMax=16`. No timed benchmark was run. |
| Documentation | 3/5 | ADR 0019 records the residuals and the C-3 response. Two points withheld for an internal contradiction: the quality-gate table in COMPLETION-MATRIX.md still says Graphify "not yet run on this branch" and "VM matrix ... write rows none", while COUNCIL.md and the PR body claim a Graphify run at `6a1b0f1c` and 42/42 VM runs. |
| Scope compliance | 5/5 | Head commit touches only the two docs files and two schema description lines. The whole range stays inside S1. |

## Gates

| Gate | Result |
|---|---|
| High-risk bar of 95 | Fail (88) |
| Graphify for `79aca170` | Fail. No index for this SHA; the PR claims one at parent `6a1b0f1c`, which is not a pass. No Graphify installed or run here. |
| Disposable Debian 13 / Ubuntu 26.04.1 VM for `79aca170` | Fail / unverified. The PR's report is at `/mnt/tank/claude-vms/artifacts/hc-storage/REPORT.md`, which is not readable from this machine (permission denied) and must not be reached (host `tank` pool). |
| Required race tests | Pass. See commands. |
| Rejection gates (critical/high security defect, data-loss path, failing required test, fabricated results) | Pass. None found. |
| CI | `check` job passed (15m13s); `install-matrix` jobs fail at the `apt-get update` step; run 50945773171 was still in progress at grading time. |

## Checked behavior

- `run.go` is the only `exec.Command` site and it re-checks `storageapply.ValidArgv` immediately before exec. `argv[0]` picks the tool; the trusted path comes from `SecureToolPath`, and only `argv[1:]` is passed to exec.
- The grammar has exactly three argv forms (`sfdisk --wipe=always --wipe-partitions=always -- <whole-disk by-id>`, `sfdisk --json -- <whole-disk by-id>`, `mkfs.ext4 -q -- <by-id>`). The only operand is a `/dev/disk/by-id/...` path after `--`; kernel names, dm/md/loop/zvol/sr and dotted names are refused (`refusedKernelDisk`), and the path must resolve through a single symlink to one node directly under `/dev` (`resolve`).
- `review` computes `sha256(kind, identity-kind, identity-value, by-id, rdev, extent, [sector, size, script])`; `apply` re-reviews and runs only when the fresh digest equals the reviewed one. A changed disk is a conflict and nothing runs. After the command the device is inspected again; a changed rdev makes the outcome `uncertain`, and nothing is retried.
- Protected devices: mounts and swap are read from `mountinfo`/`swaps`; holders and slaves from sysfs; stack labels (ZFS `pool_guid`/`is_spare`/`is_l2cache`, LVM2 `LABELONE`/`LVM2 001`, md `0xa92b4efc`, Btrfs `_BHRfS_M`) are read read-only from the device. A partition target also inherits its parent disk's mounts, holders and labels (`Inspect`).
- The broker no longer holds device access: `RootSfdiskGPT`, `RootSfdiskJSON` and `RootMkfsExt4` are removed from `runner.go`, and the `storage.partition` / `ext4.format` ops now go through `storageWrite.plan`/`apply` (PrivNone). Client timeouts were raised to outlast the helper budgets.
- The helper's host-wide `flock` (`handle.go`, `/run/.../write.lock`) serializes one write at a time across aliases; `RuntimeDirectoryPreserve=yes` keeps the lock alive across instance stop.

## Confirmed defects

None in the code.

## Residuals, re-checked in source and confirmed as documented (not new defects)

- **C-3-1 / TOCTOU:** no file descriptor is held across the exec. sfdisk/mkfs open the by-id path themselves, so a udev relink between the final review and the exec can retarget the path; the rdev is re-checked only after the command, and a change is reported `uncertain`. Matches ADR 0019 section 4.
- **Serial not read back:** the helper never reads the disk serial/WWN back. `plan.go` passes `storagecap.DigestDevices(devs)` as both `IdentityDigest` and `ObservedDigest`, so the identity observation compares the requested identity with itself. The rdev *is* read back and bound into the digest; the serial/WWN is only checked against the by-id basename on the broker side (`ext4IdentityAgrees`). The "refuse a disk whose serial or WWN another disk also reports" check is deferred to S2.
- **Invisible holder:** a process holding the device open with no mount and no holder (raw passthrough to a VM, or another mount namespace) is not seen; scanning other users' `/proc/*/fd` needs `CAP_SYS_PTRACE`, which the helper does not get.
- **C-3-5 / protected list / per-command journal:** persisted locks across helper exit, the protected-list file, and a per-command journal are deferred to the long-running stack kinds (ADR 0019 section 7).

## Commands

Run as uid 992, `umask 0022`, `GOPROXY=off`, nothing installed, in a detached worktree of `79aca170`:

```
go test -count=1 -race ./internal/storageapply/ ./cmd/hc-storage-apply/   # ok
go test -count=1 -race ./internal/broker/ops/ ./internal/broker/runner/ ./internal/brokerclient/ ./internal/guard/   # ok (brokerclient: no test files)
go test -count=1 -cover ./internal/storageapply/   # 77.8% of statements
gofmt -l <changed packages>   # clean
go vet <changed packages>      # clean
```
