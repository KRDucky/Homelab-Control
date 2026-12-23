# DeepSeek read-only check: S3 LVM findings

- **Agent:** ANALYST / DeepSeek (task S3-lvm-findings)
- **Checked commit:** `50c29fa730554ab1a70efe72bd66cb57d9dd1126` on `origin/feat/storage-s3-lvm`
  (PR 241), parent `7c58564027b9b289b5c95aeb1adecd4870a4f755`.
- **Verdict:** all five claims are **present** at this commit. Findings are from reading the code and
  running the tests, not from the commit message. The XFS tip `ed47e84` was not reviewed for these
  claims.

## Claim 1 — the digest binds data-disk count, cache presence and each disk's role: present

`backend/internal/storageapply/planlvm.go`:

- `:162` the digest fields add `"data=" + strconv.Itoa(len(l.Disks))` and
  `"cache=" + strconv.FormatBool(l.Cache != nil)`.
- `:164` `add` takes a `role`; `:175` appends `role` (then kind/value/by-id/rdev/pe) to the fields;
  `:180` calls `add(d, "data")` for each data disk and `:188` `add(*l.Cache, "cache")` for the SSD.

So a token reviewed for one layout (e.g. three data disks, no cache) has a different digest from a
different layout (two data disks + cache) and is refused. Test `TestLVMDigestBindsDiskRoles` (and
`TestLVMDigestBindsTheLayout`) cover this.

## Claim 2 — each by-id path is checked against the pinned device before every LVM command; a relinked path stops the run (failed vs uncertain); the gap is visible: present

`backend/internal/storageapply/planlvm.go`:

- `:402` `errRelinked`.
- `:442-447` `stillPinned` re-resolves each disk's by-id path (`rdevOf(d.byID)`) and requires it to
  equal the reviewed `d.rdev`.
- `:451` `run` calls `stillPinned()` before `StepLog` and `:455` `host.Run(ctx, argv, nil, timeout,
  nil)` — note the final `nil`: the LVM command gets no pinned descriptor and opens the by-id path
  itself.
- `:468-473` on `errRelinked`: `len(done) == 0` → `OutcomeFailed` ("... nothing was written."),
  otherwise `OutcomeUncertain` ("Commands that exited 0 before it: ... The volume group may be
  incomplete. Nothing further was run.").

The gap is visible in the code: `stillPinned` checks the path and returns, then `host.Run` re-opens
the same by-id path through LVM (not through the pin), so a relink in that window is not caught by
this check. The ADR note (0019) states it stays, like the opener-scan-to-command gap. Test
`TestLVMStopsWhenAPathIsRelinked` covers the failed/uncertain split.

## Claim 3 — a disk with a filesystem/LUKS/swap/partition-table signature in its first 1 MiB is refused at review and again under the pins: present

- `backend/internal/storageapply/member.go` `:128-...` `fsSignature` reads the first `1 << 20`
  bytes (`:129`) and names ext2/3/4, XFS, Btrfs, LUKS, swap, ISO 9660, a GPT, or an MBR/boot sector;
  any read error is returned (an unread disk is not blank).
- `backend/internal/storageapply/device.go` `:113`/`:117` `Inspect` calls `d.signature` and stores it
  in `fact.Signature`.
- `planlvm.go` `:113-114` `vetLVMDisk` refuses when `fact.Signature != ""` ("holds ... ; volume
  groups are built on blank disks. Erase it first").
- "Again under the pins": `applyLVM` re-runs `reviewLVM` after pinning (`:434-436`), which calls
  `vetLVMDisk` again, so a signature written between review and pin refuses with nothing written.
  Tests `TestLVMRefusesANonBlankDisk` and `TestFSSignature`.

## Claim 4 — the cache disk enters the devices file only after its pvcreate/vgextend and a PV read-back; then PVs are listed without --devices and every reviewed disk must appear: present

`backend/internal/storageapply/planlvm.go`:

- `:488` data disks read back (`checkPVs(..., l.disks, false)`) before anything is added.
- `:491` `usesDevicesFile`; `:499` data disks added to the devices file.
- `:510-512` (`steps[3]`/`steps[4]` are the SSD's `pvcreate`/`vgextend`, see `steps()` `:234-...`),
  then `:513` `checkPVs(..., []lvmDisk{*l.cache}, false)` reads the SSD back, and only then `:517`
  `run(addDevArgv(l.cache.byID))` adds the SSD to the devices file.
- `:530-531` finally `checkPVs(host, l, disks, true)` lists PVs through `pvsDiscoveryArgv` (no
  `--devices`, see `lvmgrammar.go` `pvsDiscoveryArgv`) and requires every reviewed disk to appear.
  Tests `TestLVMChecksTheCachePV`, `TestLVMChecksDiscoveryThroughTheDevicesFile`, `TestLVMAddsPVsToADevicesFile`.

## Claim 5 — read-back uses `lvs -a`; for a cached volume the cache sits on `<lv>_corig`, the cache volume on the reviewed SSD, the origin has the reviewed RAID type and size, and each RAID image lies on its own reviewed data disk: present

- `backend/internal/storageapply/lvmgrammar.go` `:126-127` `lvsArgv` now includes `-a` and the
  `devices` output column.
- `planlvm.go` `checkLV`:
  - `:328` `byName` keys are `strings.Trim(r.Name, "[]")` (hidden LVs are bracketed by `lvs -a`).
  - `:337-339` for a cached volume `raid = l.lv + "_corig"` and the cache volume is
    `l.lv + "_ssd_cvol"`; `:348` `top.Devices != raid+"(0)"` ensures the cache LV layers on the
    origin; `:350` `!onDisk(cvol.Devices, l.cache.rdev)` ensures the cache volume is on the reviewed
    SSD; `:342-346` checks `Segtype == "cache"`, size and mode.
  - `:358-360` the origin (`raid`) must have `r.Segtype == l.profile` (the reviewed RAID type) and
    `r.Size == want`.
  - `:366-381` each `raid+"_rimage_"+i` must lie on a distinct reviewed data disk (`onDisk` against an
    unused `d.rdev`), and `len(used) != len(l.disks)` is refused.
  - `onDisk` (`:389-...`) accepts a `devices` value like `/dev/vdb(1)` and checks the device number via
    `samePVPath`.
  Test `TestLVMChecksTheRAIDUnderTheCache` (and `TestLVMRAID6WithCache`).

## Evidence

Ran (non-root, `GOPROXY=off`, `umask 0022`, fixtures only, no host disk):

```
cd backend && umask 0022 && GOPROXY=off go test -count=1 ./internal/storageapply/
```

Result: `ok`. The regression tests for each claim pass individually, including
`TestLVMDigestBindsDiskRoles`, `TestLVMStopsWhenAPathIsRelinked`, `TestLVMRefusesANonBlankDisk`,
`TestFSSignature`, `TestLVMChecksTheCachePV`, `TestLVMChecksDiscoveryThroughTheDevicesFile`, and
`TestLVMChecksTheRAIDUnderTheCache`.

Read-only; only this new file is written. `COUNCIL.md` and product code are untouched.

## Addition — the XFS tip `e14f3a3504681d02ce30403f955b2be07269262a`

FOREMAN moved the XFS tip after the first note. The five claims were re-checked at
`e14f3a3504681d02ce30403f955b2be07269262a` on `origin/feat/storage-s4-mkfs` (PR 242), whose parent
`279fdbb` merges `ed47e84` with `50c29fa`, so this tip does contain the RAID commit. The new XFS and
Btrfs mount/format claims in `e14f3a` are out of scope for this read.

- `planlvm.go` **matches** `50c29fa` byte-for-byte, so claims 1, 2, 4 and 5 hold with the same logic and
  line numbers cited above.
- `lvmgrammar.go` **matches** `50c29fa`, so `pvsDiscoveryArgv` (no `--devices`) and `lvsArgv` (`-a` +
  `devices` column) are unchanged.
- Claim 3 still holds: `fsSignature` (first 1 MiB) is byte-identical (`member.go:129-...`); the
  `DeviceFact.Signature` field and `d.signature("/dev/"+name)` call are present (`device.go:30/33/113/117`);
  and `vetLVMDisk` still refuses on `fact.Signature != ""` (`planlvm.go:113-114`, matching file). The
  re-review under the pins is unchanged (`planlvm.go:434-436`).
- The three differing files differ only on XFS/Btrfs work, not the LVM findings:
  - `device.go`: `mountBusy`/`mountSource`/`sourceRdev` (Btrfs anonymous-device mount-source detection),
    around `:250-318`; the `Signature` parts are unchanged.
  - `member.go`: `memberLabel` now reports `multi-device Btrfs` only when the 64 KiB superblock has a
    device count other than 1 (`:92-100`); `fsSignature` and `signature` are unchanged (a single-device
    Btrfs remains a plain filesystem signature).
  - `docs/adr/0019-storage-write-helper.md`: appends an "XFS and Btrfs (S4)" section; the "Independent
    review of the LVM kind" section is intact, including the gap note ("The gap between the check and
    LVM's own open stays, like the gap between the opener scan and the command (accepted residual)").

Verdict: all five LVM findings remain present at `e14f3a`; no claim is missing or weakened by the merge.
