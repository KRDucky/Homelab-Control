# DeepSeek read-only check: S4 XFS/Btrfs findings

- **Agent:** ANALYST / DeepSeek (task S4-xfs-findings)
- **Checked commit:** `e14f3a3504681d02ce30403f955b2be07269262a` on `origin/feat/storage-s4-mkfs`
  (PR 242), parent `279fdbbb116a406445e6f9624b1b6632f461411b`.
- **Verdict:** all five claims are **present**. Findings are from reading the code and running the
  tests, not from the commit message. The five RAID claims in `50c29fa` were already checked and are
  not re-read here.

## Claim 1 — a mount is refused when another block device carries the same filesystem id; every block device is scanned; the post-start gap is visible: present

`backend/internal/storageapply/planmount.go`:

- `:311-322` `uniqueUUID` calls `host.UUIDHolders(uuid)` and refuses (`CodeConflict`) when any holder
  is `!= rdev` ("another block device ... holds a filesystem with the same UUID ...") or when the
  reviewed `rdev` is absent. Called at review (`:137`) and again at the last check before
  `systemctl start` (`:253`).

`backend/internal/storageapply/mountfs.go`:

- `:281-316` `UUIDHolders` reads every entry of `/sys/class/block` (partitions, md, dm, loop):
  - `:292` a device of size 0 is skipped (`sysfsUint` size `== 0`).
  - `:300` `udevUUID` checks udev's record (`/run/udev/data/b<rdev>`, `E:ID_FS_UUID=`).
  - `:304` `carriesUUID` reads the device's own ext4/XFS/Btrfs superblocks (`signatures` from
    `fsdetect.go`).
  - `:306` `os.ErrPermission`/`os.ErrNotExist` fall through to udev only.
  - `:309` any other read error refuses (`could not be read to check that no other device holds the
    filesystem UUID`).

The gap is visible: the last `uniqueUUID` check is at `planmount.go:253`, immediately before
`systemctl start` at `:256`; a copy that appears after the mount has started is not re-checked. Tests
`TestUUIDHoldersReadsEveryBlockDevice` and `TestMountRefusesADuplicateUUID`.

## Claim 2 — only a Btrfs mount with an anonymous device number is matched through its source path: present

`backend/internal/storageapply/device.go`:

- `:295-306` `mountSource` returns `""` unless `strings.HasPrefix(fields[2], "0:")` (anonymous major
  0) and the line's filesystem type is `btrfs` (`:300`); otherwise field 3's device number is
  authoritative.
- `:308` `sourceRdev` resolves the source `/dev` path via `rdevOf`.

`mountfs.go` `:208` sets `st.Rdev = f[2]`; `:210` overrides it only when `mountSource` returns a
value (Btrfs anonymous). Test `TestMountBusyFindsBtrfsBySource` also asserts an XFS/ext4 line, and a
Btrfs line with a real device number, keep field 3.

## Claim 3 — the review text names the filesystem and access and warns about journal/log replay even read-only: present

`backend/internal/broker/ops/storagemount.go` `:111-132` `mountText`:

- names the filesystem (`ext4`, `XFS`, `Btrfs`), the access (`read-write`/`read-only`), and a
  per-filesystem replay clause (`ext4 replays its journal` / `XFS replays its log` / `Btrfs replays
  its log tree`), ending in "... Mounting can still write to it: <replay> if it was not cleanly
  unmounted, even for a read-only mount." (`:132`). Used at `:148` with `res.Facts.FSType` and
  `a.ReadOnly`. Test `TestMountReviewNamesTheFilesystem`.

## Claim 4 — formatting XFS/Btrfs over an existing filesystem is refused before the format and again while the disk is held open; tests cover ext4/XFS/Btrfs: present

`backend/internal/storageapply/plan.go` `:122-129`: for `KindMkfsXFS`/`KindMkfsBtrfs`, `Signatures`
reads the ext4/XFS/Btrfs superblocks and refuses (`CodePolicy`) when any is found ("it holds a ...
filesystem, and mkfs.xfs/mkfs.btrfs does not overwrite one...").

Because this check lives in `review`, it runs at review and again under the pin (the apply re-review).
Tests `TestXFSAndBtrfsRefuseAnExistingFilesystem` (review, ext4/XFS/Btrfs) and
`TestXFSAndBtrfsApplyRefusesAFilesystemThatAppeared` (blank-disk digest, then a filesystem appears
before apply or under the pin via `pinHook`; nothing runs; ext4/XFS/Btrfs).

## Claim 5 — the API audit names only ext4/xfs/btrfs and wwn/nvme-uuid/serial: present

`backend/internal/api/ext4format.go`:

- `:37-38` `auditFilesystems = {"", "ext4", "xfs", "btrfs"}` and
  `auditIdentityKinds = {"wwn", "nvme-uuid", "serial"}`.
- `:42-43` `ext4FormatAudit` returns `"invalid args"` unless both are in the closed sets.

`backend/internal/api/partapply.go` `:37-39` `partitionApplyAudit` likewise returns `"invalid args"`
unless `req.IdentityKind` is in `auditIdentityKinds`. Tests `TestExt4FormatPlanAuditsKindOnly` and the
audit suite.

## Evidence

Ran (non-root, `GOPROXY=off`, `umask 0022`, fixtures only, no host disk):

```
cd backend && umask 0022 && GOPROXY=off go test -count=1 ./internal/storageapply/ ./internal/api/ ./internal/broker/ops/
```

Result: all three packages `ok`. The regression tests for each claim pass, including
`TestUUIDHoldersReadsEveryBlockDevice`, `TestMountRefusesADuplicateUUID`, `TestMountBusyFindsBtrfsBySource`,
`TestMountReviewNamesTheFilesystem`, `TestXFSAndBtrfsRefuseAnExistingFilesystem`,
`TestXFSAndBtrfsApplyRefusesAFilesystemThatAppeared`, and `TestExt4FormatPlanAuditsKindOnly`.

Read-only; only this new file is written. `COUNCIL.md` and product code are untouched.
