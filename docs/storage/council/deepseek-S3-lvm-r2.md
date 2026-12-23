# DeepSeek read-only check: S3 LVM r2

- **Agent:** ANALYST / DeepSeek (task S3-lvm-r2)
- **Checked commit:** `2feff32f4265e66ca0aa593ca511c46c6a3c076d` on `origin/feat/storage-s3-lvm`
  (PR 241), parent `9e59e0cd2999d6e66d8ba23ac2771cf96839d4f2` (merge of `50c29fa` and the mount
  commit `da9531a`). Not on main (`aac08377`) or the mount/mkfs tips. The mount claims at `da9531a`
  and the pin claims at `ea21950` were already checked and are not re-read here.
- **Verdict:** all six claims are **present**. Findings are from reading the code and running the
  tests, not from the commit message. The "Independent review of the LVM kind, round 2 (Codex)" note
  is a review response, not a grade of `2feff32`.

## Claim 1 — the SSD is pinned and reviewed again just before its pvcreate; a change stops the run as uncertain, SSD untouched: present

`backend/internal/storageapply/planlvm.go` `applyLVM` (after the data side, before the first SSD
write):

- `:553` `host.Pin(l.cache.byID, l.cache.rdev, l.cache.related)` — re-pins the SSD (the opener scan
  runs again).
- `:558` `vetLVMDisk(host, req.Kind, *req.LVM.Cache)` re-checks identity/size/blankness; any mismatch
  (`again.rdev != l.cache.rdev || again.pe != l.cache.pe || again.key != l.cache.key`) or error stops
  with "the SSD ... changed since the review (...), so it was not touched" (`:563`).
- `stop` returns `OutcomeUncertain` for a plain error once any command has run (`done` is non-empty
  after the data side), so the run is uncertain, and the SSD is untouched because the re-check happens
  before `pvcreate`/`vgextend` on it.

Test `TestLVMChecksTheSSDAgainBeforeWritingIt`.

## Claim 2 — blank needs udev agreement; the own read adds F2FS/ReiserFS/JFS/bcache; no udev record is not blank: present

`backend/internal/storageapply/member.go`:

- `:110` `signature` reads the disk's own first 1 MiB (`fsSignature`), then the udev record.
- `:129` a disk with no udev record returns `"content udev has not probed (no udev record)"` (not
  blank).
- `:135` a record naming `E:ID_FS_TYPE=` or `E:ID_PART_TABLE_TYPE=` returns "a ... signature (found
  by udev)". Blank (`""`) is returned only when the own read is empty and udev has a record with no
  filesystem or partition-table type.
- `:178/:190/:192/:194` `fsSignature` now also names F2FS (`0x400`), ReiserFS (`0x10034 "ReIsEr"`),
  JFS (`0x8000 "JFS1"`), and bcache (`0x1018`).

Test `TestSignatureReadsTheDiskThenUdev`.

## Claim 3 — `lvs -a` accounts for every LV; RAID built from its images in order; image size from geometry; image + rmeta on one disk; no duplicate/unexpected rows; cache on SSD: present

`backend/internal/storageapply/planlvm.go` `checkLV` (`:332`):

- `:361` a row listed twice is refused ("lvs listed %s twice").
- `:364` a row not in the plan is refused ("holds %s, which was not created here").
- `:401` the RAID LV's devices must be exactly its images in order
  (`raid_rimage_0(0), raid_rimage_1(0), ...`).
- `:404` each image must be `linear` of `l.extents*LVMExtent/dataStripes(profile, n)` bytes (size from
  the geometry).
- `:417` each image and its `_rmeta_` must sit on one reviewed data disk of its own
  (`onDisk(img.Devices, d.rdev) && onDisk(meta.Devices, d.rdev)`, each disk used once).
- `:385` the cache LV (`<lv>_ssd_cvol`) must be on the reviewed SSD ("the cache of ... is not on the
  reviewed SSD").

Test `TestLVMChecksTheRAIDUnderTheCache` (out-of-order images, a row twice, an unexpected row).

## Claim 4 — `lvmconfig` must answer exactly `use_devicesfile=0` or `=1`; anything else is uncertain: present

`backend/internal/storageapply/planlvm.go` `usesDevicesFile`:

- `:620` `"use_devicesfile=1"` -> true; `:622` `"use_devicesfile=0"` -> false.
- `:625` anything else returns an error ("neither 0 nor 1"), which `applyLVM` surfaces through
  `stop(err)` -> `OutcomeUncertain`.

Test `TestLVMRefusesAnUnknownDevicesFileAnswer`.

## Claim 5 — deadlines nest (LVMBudget counts pins; 27/28/30 min; handlers extend the HTTP write deadline): present

- `planlvm.go:34-35` `LVMBudget` adds `(MaxLVMDisks+2)*PinBudget()` — the open-file check of every
  data disk plus the SSD's two checks.
- `backend/internal/broker/ops/ops.go:504` `storage.lvm.create.apply` `Timeout: 27 * time.Minute`.
- `backend/internal/brokerclient/client.go:123` `storage.lvm.create.apply: 28 * time.Minute`.
- `packaging/common/homelab-control-storage-apply@.service:83` `TimeoutStartSec=30min`.
- Storage write handlers extend the HTTP write deadline past the client's:
  `api/docker_onboarding.go:541` `brokerWriteDeadline` (`setLongWriteDeadline` to
  `brokerclient.DefaultDeadline(op)+30s`), called at `ext4format.go:91`, `partapply.go:100`, and
  `mountapply.go:116` (which also carries `storage.lvm.create.apply` and unmount via `c.op`).

Tests `TestStorageApplyOpsOutlastTheHelper`, `TestStorageApplyDeadlinesNest`,
`TestBrokerWriteDeadlineOutlastsTheClient`.

## Claim 6 — the guard requires every LVM sandbox directive the unit needs: present

`backend/internal/guard/guard_test.go` `TestStorageApplyHelperConfined` now asserts (in the
`if !lines[want]` loop, so "must be present", not just "may be present") the LVM directives:
`DeviceAllow=block-sd/blkext/virtblk/device-mapper rw`, `DeviceAllow=/dev/mapper/control rw`,
`ReadWritePaths=-/run/lvm -/run/lock/lvm -/run/dmeventd-server -/run/dmeventd-client`,
`ExecStartPre=-+/usr/sbin/modprobe -q -a dm-raid dm-cache dm-cache-smq`,
`ExecStart=/usr/lib/homelab-control/hc-storage-apply`, `LimitMEMLOCK=128M`.

## Left open (as the commit states, the accepted residual)

LVM still opens each disk by its by-id path: the helper checks that the path still names the held
device, then LVM opens that path, and a link can change between the check and that open. Not marked
closed, per the task.

## Evidence

Ran (non-root, `GOPROXY=off`, `umask 0022`, fixtures only, no host disk):

```
cd backend && umask 0022 && GOPROXY=off go test -count=1 ./internal/storageapply/ ./internal/api/ ./internal/broker/ops/ ./internal/guard/ ./internal/brokerclient/
```

Result: four packages `ok` (`brokerclient` has no test files). Claim-specific tests pass, including
`TestLVMChecksTheSSDAgainBeforeWritingIt`, `TestSignatureReadsTheDiskThenUdev`,
`TestLVMChecksTheRAIDUnderTheCache`, `TestLVMRefusesAnUnknownDevicesFileAnswer`,
`TestStorageApplyOpsOutlastTheHelper`, `TestStorageApplyDeadlinesNest`,
`TestBrokerWriteDeadlineOutlastsTheClient`, and `TestStorageApplyHelperConfined`.

Read-only; only this new file is written. `COUNCIL.md` and product code are untouched.
