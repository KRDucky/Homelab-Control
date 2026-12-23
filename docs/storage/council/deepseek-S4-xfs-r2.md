# S4-xfs-r2 — read-only check of the second XFS/Btrfs review

- Read target: `a0b6102ff0eca2af10a0177664579f21eb87afd2` on `origin/feat/storage-s4-mkfs` (PR #242). Parent is the merge `93e7dd52230dab39c36c5c65d2d1e99e3b2e108e`.
- This commit's own diff is only `docs/adr/0019-storage-write-helper.md` (the "Round 2 (Codex, 2026-12-23)" note) and `schemas/openapi/homelab-control.v1.yaml`. The scan and the tests were already in the merged parents and were read at `a0b6102`.
- The score 90 covers only `d2b71a1`, not `a0b6102`. ADR 0019 stays Proposed. This is not a release. No grade.

## Verdict

All four claims are present. None is only in the design note; each is backed by code, a test, or the OpenAPI file.

## 1. The XFS and Btrfs filesystem-id scan keeps all three superblock reads — present

`backend/internal/storageapply/fsdetect.go` (from the merged parents, unchanged by this commit):
- The `signatures` slice holds exactly three readers — ext4 (offset `superblockOffset`), XFS (`xfsSuperblockOffset = 0`, line 21), Btrfs (`btrfsSuperblockOffset = 65536`, line 22) — at lines 39–61.
- `backend/internal/storageapply/mountfs.go` `carriesUUID` (lines 409–427) loops over all of `signatures`, so the scan still reads all three superblocks when checking for a filesystem UUID.
- Test `TestUUIDHoldersReadsEveryBlockDevice` (`mountfs_test.go:230`) plants one ext4, one XFS and one Btrfs device and expects all three to be found (lines 254–261).

## 2. Fail-closed scan with udev fallback — present

`backend/internal/storageapply/mountfs.go` `UUIDHolders` (lines 345–389):
- A device whose `size` cannot be read refuses: `d.sysfsUint(.../size)` error returns `cannot(name)` (359–362).
- A device with neither a readable superblock nor a udev record refuses: the `default` branch of the switch (384–385) returns `cannot(name)` when the superblock read errors and no udev record exists.
- A device the sandbox cannot open is judged from udev alone: the case `(errors.Is(err, os.ErrPermission) || errors.Is(err, os.ErrNotExist)) && recorded` (381) accepts udev's record as the source of truth.
- Tests: `TestUUIDHoldersFailsClosed` (`mountfs_test.go:354`) covers "no udev record, no read", "no node, no udev record", and "size unreadable" all refusing with `CodeUnavailable` (379–381); `TestUUIDHoldersReadsEveryBlockDevice` covers the mode-000 device judged by udev alone and the unreadable device with no record refusing (264–296).

## 3. Pre-start duplicate only undoes the table and directory — present

`backend/internal/storageapply/planmount.go` `applyMount`:
- `uniqueUUID(host, m.uuid, m.rdev)` runs as the last check before start (292); on a duplicate it returns via `undo(err.Error())` (293).
- `undo` (226–244) restores `/etc/fstab` (`RestoreFstab`, 228), runs `systemctl daemon-reload` (235), and removes the directory it made (238); it never runs `systemctl stop`. `rollback` (250) is the only path that stops the unit and is reached only after a `systemctl start` was attempted (295).
- The regression `TestMountPreStartRefusalNeverStops` (`planmount_test.go:547`) asserts the exact command list `{daemon-reload, daemon-reload}` with no start and no stop (575–578), and the "clone appears" case (556–559) mounts a foreign filesystem during the scan (`h.onScan`) while `h.holders` gains a second device, then verifies the foreign mount was not stopped (582–583).
- `TestMountRefusesADuplicateUUID` (`planmount_test.go:524`) covers the duplicate at review and the unreadable-scan refusal.

## 4. Public API description — present

`schemas/openapi/homelab-control.v1.yaml`:
- Mount summary names all three: `summary: Review a persistent ext4, XFS or Btrfs mount ...` (5591), with the description "reads the filesystem's own superblock for its type ... ext4, XFS and Btrfs" (5594–5597).
- Duplicate-id conflict in the 409 responses: "another block device carries the same filesystem UUID" (5618 for `/storage/mount/plan`, 5649 for `/storage/mount/apply`).
- Empty filesystem default of a format: the `/ext4/format/plan` (4656) and `/ext4/format/apply` (4693) request bodies change the filesystem enum to `['', ext4, xfs, btrfs]`, whose description says "Absent or empty means ext4".

## Tests run

None. This was a read-only check; `make check`, a VM, and the lab scripts were not run, per scope. Each claim was verified by reading the cited files at `a0b6102`.
