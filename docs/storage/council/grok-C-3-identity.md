# C-3-1 at fc791e7: identity read-back

- **Reviewer:** SENTINEL. Read-only. This is not a grade and not an approval.
- **Code:** `origin/feat/storage-s2-wire` at `fc791e7f15bb5ae493b72a3c50ef8b63a1a9a60e` (2026-12-22 04:03:34 UTC). Parent `d53e29d92d98b02b9ca926f4f00f8c0526468bf7`. Subject: the write helper reads the disk identity back and refuses shared identities. The Storage page path in that parent is not part of this check.
- **Earlier mark:** `754dc1a29244a044718c12841cbfd25f5f9e80f2` left C-3-1 open at `79aca170`.
- **ADR 0019:** status line is still **Proposed**. This review does not accept it.

## Result

C-3-1 is **partly closed**.

The new code does what the new ADR sentence says: the helper reads an identity from sysfs and refuses the write when the disk does not report the reviewed identity, or when another counted disk reports it. Three parts of the old finding are still open. No new confirmed defect turned up in the files read. A few limits are guesses, not defects.

## Confirmed closed

The reviewed identity is compared with what sysfs says, before the command runs.

- `Disks.Inspect` reads identities for the whole disk, or for the parent disk when the target is a partition (`backend/internal/storageapply/device.go` lines 134–143).
- `diskIdentities` reads `/sys/block/<disk>/wwid`, `device/wwid`, `serial`, and `device/vpd_pg80` (`identity.go` lines 67–96). `naa.` and `eui.` become a `wwn:` key. `uuid.` becomes an `nvme-uuid:` key. `t10.` and `nvme.` vendor strings are ignored (`wwidKey`, lines 37–45). The virtio `serial` file and a SCSI VPD page 0x80 serial become a `serial:` key (`vpdSerial`, lines 51–59). The NVMe controller serial is not read: the test fixture puts one at `device/serial` and the expected NVMe result is only the EUI (`identity_test.go` lines 51–67).
- A missing attribute is empty. Any other read error refuses (`optionalText`, lines 138–148).
- `review` refuses with `policy_denied` when the reviewed key is not in that list, and when `Shared` names another disk for that same key (`plan.go` lines 103–111). `Apply` calls `review` before `Run` (`plan.go` lines 194–205), so this refusal is before `sfdisk` or `mkfs.ext4`.
- Other disks come from `/sys/block`. The disk itself is skipped. So are names starting with `loop`, `ram`, `zram`, `dm-`, `md`, `sr`, or `nbd` (`otherIdentities` and `skipDisk`, lines 102–135). `TestOtherIdentitiesSkipsItselfAndNonDisks` expects a loop serial equal to the target serial not to count.
- A partition uses the parent disk name for this read (`device.go` lines 134–137).

## Confirmed still open

These are the same three residuals. This commit does not add code that closes them, and the ADR diff still states them.

- No file descriptor is held across the command. `Apply` still checks, then `Run` opens the by-id path itself (`plan.go` lines 200–206). The ADR response still says sfdisk and mkfs open the device.
- A by-id name can still change after that check and before the tool opens it. Refusing a shared identity removes the usual reason for that relink. It does not hold the path. The ADR diff keeps this sentence, and says a device-number change after the command is reported `uncertain`, which does not undo a write.
- A process that holds the disk open, with no mount and no holder, is still invisible. The ADR diff still says so. Nothing in these files reads another process's file descriptors.

The helper files read here still do not compare a serial typed from the disk label. The ADR response says the UI asks for that serial. The page path was left out of this check, so that sentence was not verified.

## Not a confirmed defect

`TestInspectReadsTheDiskIdentityForAPartition` does not call `Inspect`. It calls `diskIdentities` and `otherIdentities` (`identity_test.go` lines 109–122). The partition wiring is in `Inspect`, not in that test. That is a test gap, not a hole in the check.

`otherIdentities` keeps one name when several other disks share a key (`identity.go` lines 120–122). The write is still refused. The message names one of them.

## Guesses, not findings

- `skipDisk` does not name zvol or Ceph `rbd` devices. If one of those reports the same identity, a write would be refused. That is fail-closed. It was not seen on a machine.
- A serial match is exact, including case (`identityKey` default, lines 31–32). A spelling difference refuses. It does not let a different disk through.
- The VPD parser matches the comment in `vpdSerial`. This review did not read a live kernel's `vpd_pg80` file.
- Another disk could be plugged in after the scan and before the tool opens the path. That is the same short window as the by-id residual, not a separate confirmed bug.

## Not checked

No tests were run. No host disk and no `tank` pool were touched. `main.go` is not in this commit's diff. The Storage page was not read. Graphify was not installed.

## Commands

`git fetch` of `fc791e7`, `git show` and `git diff` of `identity.go`, `identity_test.go`, `device.go`, `plan.go`, and `docs/adr/0019-storage-write-helper.md` against `d53e29d9`. The docs worktree was clean at `754dc1a29244a044718c12841cbfd25f5f9e80f2` before this file.
