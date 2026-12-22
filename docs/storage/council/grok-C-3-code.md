# C-3 code review of the S1 storage write helper

- **Reviewer:** SENTINEL. Read-only. This is not a grade and not an approval.
- **Code read:** `origin/feat/storage-s1-write-helper` at `79aca17096c0c5f9d0dfbb756a2006fce1575637` (author KRDucky). Direct parent `6a1b0f1c14a2b5380c8199c63d3e828896cb6226`. Also in the history: `17df0d49845c2a6a95346740e170d78a438a116e`, `efd8e0cfba7cf9e6d6a074a9564bbf41e1026af8`, `bc983925bb7be422a2ac36f99bf08d92827dc03a`, then `main` at `6b080baf539893fb1a68ea19562a50dd769f6093`. No pull request was reviewed.
- **Claims taken from:** `docs/storage/COUNCIL.md` "Replies to council" at that commit, and the OpenAPI text added in `79aca170`. Those sentences are claims. The code is the check.
- **ADR 0019:** still **Proposed**. This review does not accept it, does not activate production, and does not authorize a stable release.
- **Not done:** no implementation, no build, no install, no `make check`, no test run, no host-disk or `tank` test, no merge, no grade. The feature branch was not committed to and was not pushed.

## Claims

| Claim | Mark | Where |
|---|---|---|
| A partition target inherits its disk's mounts, holders and labels | Confirmed | `79aca170`, `backend/internal/storageapply/device.go` |
| ZFS hot spare and L2ARC labels are refused | Confirmed | `79aca170`, `backend/internal/storageapply/member.go` |
| The partition extent is in the format digest | Confirmed | `79aca170`, `backend/internal/storageapply/plan.go` |
| Two residuals are recorded, not fixed | Confirmed | `79aca170`, ADR 0019 section 4 |
| Partitions have no `slaves` directory; a successful GPT write was reported uncertain | Confirmed as a code fix in `6a1b0f1c` | `device.go` `hasHolders` |
| An ineligible disk returns 403 and nothing ran | Confirmed for the apply-time check | OpenAPI at `79aca170`; broker `storageapply.go` |

### Partition inheritance. Confirmed.

- **Severity named by the council:** high.
- **Evidence:** `Disks.Inspect` in `device.go` lines 103–129. When the target has a sysfs `partition` file, `parentDisk` (lines 133–147) names the disk. The partition fact then ORs in that disk's own mount and swap (`busy` with no sibling list, lines 119–123), that disk's holders, and, if the partition itself has no stack label, the disk's label (`member` on the parent, lines 124–128).
- **Expected:** a partition write is refused when the whole disk is mounted, held, or labeled, even if the partition node itself is idle.
- **Observed:** that is what `Inspect` does. Sibling partitions are excluded on purpose: ADR 0019 section 4 says so, and `TestPartitionParentDisk` asserts a mount of `vda2` does not make the parent of `vda1` busy. The test checks `parentDisk`, `extent`, and `busy` separately. It does not call `Inspect` on the partition. The inheritance itself is in `Inspect`.
- **Commit:** present at `79aca170`. Introduced for this finding in `17df0d49`.

### ZFS hot spare and L2ARC. Confirmed.

- **Severity named by the council:** medium.
- **Evidence:** `memberLabel` in `member.go` lines 69–73 treats the bytes `is_spare` or `is_l2cache` in any of the four ZFS label name-value windows like `pool_guid`: the result is `"ZFS pool"`. `review` in `plan.go` lines 99–101 refuses a non-empty `Member` with `policy_denied`, before any command. `TestMemberLabel` plants those bytes and expects `"ZFS pool"`.
- **Expected:** a hot spare or L2ARC label refuses the write.
- **Observed:** the code refuses when those ASCII strings sit in the scanned window. This is a byte search, the same kind of search as `pool_guid`, not a parsed ZFS label. A label that does not contain those exact bytes in that window would not match. That limit was not measured on a real pool.
- **Commit:** `79aca170`. Introduced in `17df0d49`.

### Partition extent in the format digest. Confirmed.

- **Severity named by the council:** low.
- **Evidence:** `review` puts `fact.Extent` in the digest fields (`plan.go` line 104). `extent` is `start` and `size` from sysfs (`device.go` lines 150–159), and `Inspect` fills it only for a partition (lines 111–114). `TestMkfsDigestBindsPartitionExtent` changes the extent, applies the old digest, and expects `conflict` with zero writes.
- **Expected:** a format plan does not stay valid if the partition moves and the device number stays the same.
- **Observed:** the digest changes with the extent, and apply refuses before `Run`.
- **Commit:** `79aca170`. Introduced in `17df0d49`.

### Two residuals, recorded and not fixed. Confirmed.

- **Evidence they are not fixed:** `Inspect` resolves the by-id symlink once (`device.go` lines 162–197) and does not keep a file descriptor. `Apply` then runs argv that still contains the by-id path (`plan.go` lines 181–196, `grammar.go` lines 30–36). Nothing reads `/proc/*/fd`. A process that holds the device open, with no mount and no holder, does not set `Mounted` or `HasHolders`.
- **Evidence they are recorded:** ADR 0019 section 4, lines 117–125. A device held open without a mount or holder is not seen. A udev relink between the check and the exec can point the by-id path at another disk; the device number is checked again after the command and a change is `uncertain`, which does not undo the write.
- **Expected if they had been fixed:** the write would not start in either case.
- **Observed:** both are still possible. The post-exec device-number check only changes the report.
- **Commit of the record:** `79aca170` (the ADR text is already in the parent history; this commit did not change the ADR).

### Missing `slaves` directory, and the uncertain GPT report. Confirmed as a code fix.

- **Evidence:** `hasHolders` (`device.go` lines 345–360) ignores a missing `slaves` directory and still fails closed when `holders` is missing. `TestHoldersDirectoryRequired` expects that. Commit `6a1b0f1c` is the change: its message says Ubuntu 26.04 has no `slaves` directory on a partition, so the post-write inspect failed and a GPT write that had succeeded was reported `uncertain`.
- **Why that report follows from the old code:** `Apply` inspects again after the command (`plan.go` lines 197–202). `classify` (`plan.go` lines 217–225) returns `uncertain` when that inspect errors and the tool exited 0. A missing `slaves` directory was such an error before `6a1b0f1c`.
- **Expected:** a partition with holders and no slaves directory is readable, so a confirmed write is not turned into `uncertain` for that reason alone.
- **Observed in source:** that is the code at `79aca170`. The Ubuntu 26.04 run is the author's report in `6a1b0f1c`. This review did not repeat it.
- **Commit:** fixed in `6a1b0f1c`, still present at `79aca170`.

### OpenAPI 403 for an ineligible disk. Confirmed for the apply-time check.

- **Evidence of the text:** commit `79aca170` changes the 403 description on both apply routes in `schemas/openapi/homelab-control.v1.yaml` (ext4 format and `storage.partition`). The new text says an ineligible disk, for example one mounted since review, returns 403 and nothing ran.
- **Evidence of the code:** `storageWrite.apply` calls `review` before it writes an intent (`backend/internal/broker/ops/storageapply.go` lines 165–171). A mounted disk fails `gate` (`plan.go` lines 143–168) with `policy_denied`. `helperRefusal` maps that to `policy_denied` and appends that nothing was partitioned or formatted (lines 76–87). `writeOpError` maps `policy_denied` to HTTP 403 (`backend/internal/api/serviceops.go` lines 70–71). `Apply` does not call `Run` when `review` fails (`plan.go` lines 188–190). `TestStorageWriteRefusesIneligibleDisks` expects `policy_denied` when the disk is mounted at apply time.
- **Expected:** apply after the disk became mounted returns 403 and does not run `sfdisk` or `mkfs.ext4`.
- **Observed:** that path does. A later window does not use 403: if the disk becomes ineligible after the broker's review and the helper then refuses, the broker records outcome `failed`, the command count in that test is 0, and the API returns HTTP 200 with that outcome (`partapply.go` lines 110–113; the same test's second half). Nothing ran in that window either. The 403 sentence matches the broker's check, not that later refusal.

## Earlier High gaps, at `79aca170`

Source of the six gaps: `docs/storage/council/grok-C-3.md` at `1c4b2cbb`. ADR 0019 section "C-3 review response" is the author's answer, not the proof.

| Gap | At this commit |
|---|---|
| C-3-1 Device identity and TOCTOU | Still open |
| C-3-2 Protected-device policy | Closed for these two kinds; the protected-list file is only deferred |
| C-3-3 Argv grammar | Closed for the two kinds that exist |
| C-3-4 Helper sandbox | Closed for the unit that was built |
| C-3-5 Lock persistence | Only deferred |
| C-3-6 Partial-failure recovery | Closed for one command; a per-command journal is only deferred |

### C-3-1. Still open.

The digest is now specific: kind, identity kind and value, by-id path, device number, partition extent, and for GPT the sector size, disk size, and script (`plan.go` lines 104–123). Apply reviews again inside the host flock before the command (`handle.go` lines 20–26, `plan.go` lines 181–196). The broker requires a strongest identity and requires the by-id basename to agree with it (`ext4format.go` `ext4IdentityAgrees`). `gate` refuses a mount or a holder, and these two kinds have no "this kind may touch a mounted stack" exception.

What is still open is the part the ADR itself calls a residual (section 4, lines 117–125): no descriptor is held across exec, a by-id relink can retarget the path the tool opens, and a process holding the device open is invisible. The device's own WWN or serial is not read back from the disk; agreement is the by-id name. Confirm is the word `partition` or `format` (`partapply.go` lines 86–87, `ext4format.go` lines 113–114), not the disk's label serial. The ADR response defers that serial to multi-disk kinds. Section 6 of the same ADR still says destructive kinds type the serial. The code does not check a serial.

### C-3-2. Closed for these two kinds. The list is only deferred.

A target is refused when it, one of its partitions, or (for a partition target) its parent disk is mounted, swap, held, or carries a ZFS, LVM2, md, or Btrfs label (`device.go` `Inspect` and `busy`; `plan.go` lines 99–101; ADR section 4 lines 100–115). That covers a mounted `/` or `/boot` when the mount source is the target or its parent disk, and a pool member such as `tank` when the label scan matches. There is no separate mountpoint-path list.

`/etc/homelab-control/storage-protected` is not read. The unit still has `InaccessiblePaths=-/etc/homelab-control` (`homelab-control-storage-apply@.service` line 61). ADR section 4 lines 127–130 defers that file to stack kinds and says an unreadable file must then refuse. S1 does not need the file only because it refuses every stack member.

### C-3-3. Closed for the two kinds that exist.

`ValidArgv` allows exactly three forms, each with `--` before the by-id path (`grammar.go` lines 38–60). `run` checks that again, rejects stdin except for the GPT write, resolves the binary with `SecureToolPath`, and uses a fixed environment (`cmd/hc-storage-apply/run.go` lines 46–60). The by-id grammar does not accept a leading dash (`grammar.go` lines 12–21). No mount, fstab, or eject kind exists, so the old path-grammar hole has nothing to attach to. A later kind that adds a path reopens it.

### C-3-4. Closed for the unit that was built.

The built unit is narrower than the Proposed text this review first read. `DeviceAllow` is read-write for `block-sd`, `block-blkext`, and `block-virtblk` only. Device-mapper is read-only. There is no `block-md`, no `/dev/zfs`, and no `/dev/mapper/control`. `@mount` stays denied. There is no `ReadWritePaths`. `ProtectSystem=strict`, `NoNewPrivileges=yes`, `PrivateTmp=yes`, `PrivateNetwork=yes`, and the capability set is `CAP_SYS_ADMIN` only (unit lines 23–61). `TestStorageApplyHelperConfined` pins those device lines and rejects `ReadWritePaths` and `[Install]`. The protected-device decision is still the planner, which is what a skipped check would rely on. That is the remaining exposure, and it is smaller than the widenings the first review marked High. No AppArmor profile is in this tree. The council note says `hc-storage-replace` has none either. This review did not compare a profile body.

### C-3-5. Only deferred.

The helper takes one non-blocking flock for the whole host and drops it when the process returns (`handle.go` lines 31–40). The broker lock is still `storage-apply:<identity>` in process memory (`storageapply.go` lines 160–164). `backend/internal/broker/writes/writes.go` is not in the diff from `6b080baf` to `79aca170`, so the journal read is still the newest 32 MiB and `Recover` still does not rebuild locks. ADR section 6 and the C-3 response say a lock that survives helper exit, and a whole-journal scan, come with the long-running kinds. `sfdisk` and `mkfs.ext4` are the only commands, and they are waited on. The kernel-reshape hole is not in these two kinds.

### C-3-6. Closed for one command. A per-command journal is only deferred.

Each apply runs one write (`sfdisk` or `mkfs.ext4`) and, for GPT, a read-only `sfdisk --json` (`plan.go` lines 196–210). A command that was started and then failed, timed out, or could not be confirmed is `uncertain` and is not retried (`plan.go` lines 217–229). The broker writes one intent before the helper apply and does not call the helper again on failure (`storageapply.go` lines 172–209). A refusal before the command does not run it. Kinds with more than one write are not in this commit. The ADR response defers a per-command journal to them. The response sentence "any failure is `uncertain`" is broader than the code: a refusal before exec is `policy_denied` or outcome `failed`, not `uncertain`.

## Commands

Read-only. `git fetch` of `feat/storage-s1-write-helper`, `git show` and `git grep` at `79aca170`, and `git diff --stat` against `6b080baf` and `6a1b0f1c`. No `go test`. The docs worktree was clean at `1c4b2cbbfa1a29b9ae1fe576cf39c9b8de49e95b` before this file.

## What this file does not do

ADR 0019 stays Proposed. S1 is not approved. A second provider's approval is not this review. Production and a stable release stay owner decisions.
