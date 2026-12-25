# ADR 0019: Storage write helper (`hc-storage-apply`)

- **Status:** Proposed (2026-12-21). Implementation authorized: owner 2026-12-21, "storage writes will
  rely on the sudo from before" (`docs/m2/OWNER-DECISIONS.md`). Acceptance, production activation and
  stable release remain owner decisions.
- **Builds on:** ADR 0001 and 0008 (broker), ADR 0011 (write framework), ADR 0018 (sudo password step-up,
  PR #233), ADR 0008 Amendment 21 (`hc-storage-replace`, the pattern reused here).
- **Implemented (S1):** kinds `partition.gpt` and `fs.mkfs.ext4`; `backend/internal/storageapply`,
  `backend/cmd/hc-storage-apply`, `packaging/common/homelab-control-storage-apply*`.

## Context

The Storage Completion Directive asks for partitioning, filesystems, mounts, LVM2 (RAID, cache, thin),
ZFS, mdadm and Btrfs creation and maintenance, expansion, migration, SMART self-tests and external-drive
eject. Today:

- `storage.partition.apply` and `ext4.format.apply` run `sfdisk` and `mkfs.ext4` as root templates **in
  the main broker**, which is `PrivateDevices=yes`. In an installed build they cannot reach a disk. Only
  static and unit tests cover them.
- `hc-storage-replace` (M9-2) and `hc-mergerfs-apply` are the working pattern: a socket-activated, opt-in
  helper unit with its own device policy, one request per connection, a fresh re-plan from the storage
  tools on every call, a review digest, a typed label serial, a closed argv grammar and stop-on-first-
  failure.
- Write locks are held in broker memory and do not survive a restart. The operation journal does.

Adding one helper per technology would multiply near-identical units, AppArmor profiles, guard tests and
packaging. Putting device access in the main broker would widen its sandbox for every op.

## Decision

### 1. One storage write helper

A new socket-activated helper `hc-storage-apply` (`homelab-control-storage-apply.socket` and
`homelab-control-storage-apply@.service`) runs every storage write except drive replacement and MergerFS,
which keep their working helpers. The unit starts with the least access the first kinds need, and each
later kind widens it only as its amendment is reviewed:

- `PrivateDevices=no`, `DevicePolicy=closed`, `DeviceAllow` read-write for `block-sd`, `block-blkext` and
  `block-virtblk` (whole disks and partitions), and read-only for `block-device-mapper`. md, zvol and
  device-mapper nodes are refused as targets. Later kinds add `block-md`, `/dev/zfs` and
  `/dev/mapper/control` when they need them.
- `CAP_SYS_ADMIN` (sfdisk re-reading the table) and, since the C-3-1 pin, `CAP_SYS_PTRACE` and
  `CAP_DAC_READ_SEARCH` only to read `/proc/<pid>/fd` (section 4); the ptrace system calls stay denied
  by `~@debug`. No network
  (`PrivateNetwork=yes`).
- `ProtectSystem=strict`: the only writable path is the runtime directory that holds the write lock.
  Later kinds add their own paths (`/etc/fstab` managed lines, `/etc/lvm`, `/etc/zfs`, `/etc/mdadm`).
- `@mount` stays denied until the mount kinds land.
- Opt-in through `/etc/homelab-control/storage-apply.enabled`, as for the other helpers. No `[Install]`.
- No AppArmor profile, like `hc-storage-replace` (owner 2026-11-20: add a profile only when a Debian or
  Ubuntu run shows that the unit sandbox is not enough).

### 2. Protocol

`storageapply.Request{version, mode: review|apply, kind, device, <kind params>, digest}`. `device` is one
by-id path and its persist identity; each kind adds one typed params struct (for `partition.gpt`, the disk
size and the slices). Unknown fields are refused. There is no argv or option string from the caller.

On **every** request the helper:

1. reads fresh evidence: `lsblk` signatures and the technology report through `storageprobe`, and the
   storage graph through `storageinfo`;
2. re-plans the action with a pure planner (`internal/storageapply/<kind>.go`), which returns the checks,
   the commands from that kind's closed grammar, and the expected post-state;
3. computes `digest = sha256(version, action, device evidence, commands)`.

`review` returns the facts and the digest. `apply` re-plans, and runs only when the plan passes and the
digest equals the reviewed one. It runs the commands in order and stops at the first non-zero exit, a
timeout or an error. It then reads the device again and, where the kind has one, reads the result back
and compares it with the plan. A command that ran and was not confirmed is reported as `uncertain`, never
retried.

The first two kinds, `partition.gpt` and `fs.mkfs.ext4`, keep the API they had in the broker: the request
names the persist identity, the broker checks that the by-id name agrees with it, and the confirmation is
the word `partition` or `format`. Kinds that act on a disk of an existing pool or array type-confirm the
label serial (owner 2026-11-07), as drive replacement does.

### 3. Closed grammars

Each kind has a validator `ValidArgv(kind, argv)` that the helper checks before every exec, whatever the
planner returned. Binaries resolve only through `storageprobe.SecureToolPath` (root-owned, not writable).
The environment is fixed. Output is capped. There is no `--force`, `-f`, `--yes`, `-y` or `--test` unless
a kind's grammar names it with a reason. Device arguments are whole-disk or partition by-id paths, or
`/dev/mapper`, `/dev/md` and pool/VG/LV names validated by each tool's own name rules. There are never
kernel names.

Initial kinds, in delivery order (each a reviewed amendment to this ADR as it lands):

| Kind | Tools | Destructive |
|---|---|---|
| `partition.gpt` (moved from the broker) | sfdisk | yes |
| `fs.mkfs` (ext4 moved; `fs.mkfs.xfs`, `fs.mkfs.btrfs` landed in S4, see "XFS and Btrfs" below; then f2fs, exfat, vfat, ntfs by capability) | mkfs.* | yes |
| `fs.mount.ext4` (ext4, XFS, Btrfs), `fs.unmount` (S4, landed; see "Persistent mounts" below) | systemctl (systemd mounts) | no |
| `lvm.raid.create` (S3, landed; see "LVM RAID volume groups" below) | lvm pvcreate, vgcreate, vgextend, lvcreate, lvconvert, pvs, vgs, lvs, lvmconfig, lvmdevices | yes |
| `lvm.pv`, `lvm.vg`, `lvm.lv` (linear, striped, raid0/1/4/5/6/10, thin), `lvm.cache`, `lvm.writecache`, `lvm.extend`, `lvm.scrub`, `lvm.repair`, `lvm.pvmove`, `lvm.convert` | pvcreate, vgcreate, vgextend, lvcreate, lvconvert, lvextend, lvchange, pvmove, vgcfgbackup | create on blank disks yes; others per kind |
| `zfs.pool`, `zfs.dataset`, `zfs.snapshot`, `zfs.scrub`, `zfs.add`, `zfs.expand` | zpool, zfs | per kind |
| `md.create`, `md.grow`, `md.check`, `md.spare` | mdadm | per kind |
| `btrfs.mkfs`, `btrfs.device`, `btrfs.balance`, `btrfs.scrub`, `btrfs.subvolume` | mkfs.btrfs, btrfs | per kind |
| `smart.selftest` | smartctl -t short/long, -X | no |
| `device.eject` | umount, cryptsetup close, sysfs `delete` | no |

### 4. Protected devices

The helper refuses, as a check that cannot be acknowledged away, a target where the device itself or any
of its partitions:

- is mounted or is swap, which covers `/`, `/boot`, `/boot/efi`, `/usr`, `/var` and the Homelab Control
  state directory;
- has holders or slaves (device-mapper, md, LVM), on the disk or on any partition;
- carries a storage stack label, read by the helper from the device, whether or not the stack is
  running: a ZFS vdev label (any of the four), an LVM2 physical volume label, an md superblock (0.90, 1.0,
  1.1, 1.2) or a Btrfs superblock. A ZFS pool member has no holder and no mount, so this check is what
  keeps a partition or format kind off the disks of a pool such as `tank`. An exported or destroyed pool
  refuses too. ZFS hot spares and cache devices are found by `is_spare` and `is_l2cache`. An unreadable
  device refuses.

A partition target also inherits its disk's state: the disk's own mounts, holders and labels refuse the
partition (a whole-disk md member with metadata at the end, or a disk held by multipath, still shows
partitions that have none of their own). Its sibling partitions do not.

The disk must also report the reviewed identity itself, read from sysfs by the helper: its `wwid`
(`naa.`, `eui.` or `uuid.`, at `/sys/block/<disk>/wwid` or `device/wwid`), the virtio-blk `serial`, or
the SCSI unit serial in VPD page 0x80 (`device/vpd_pg80`, also present for ATA disks behind libata). A
disk that does not report it refuses. So does an identity that another whole disk also reports (two
multipath paths to one disk, or a cloned serial); loop, RAM, device-mapper, md, optical and network
block devices are not counted. An NVMe controller serial is shared by its namespaces and is not used.
A missing attribute is no identity; any other read failure refuses.

**Pinned device (C-3-1 remainder).** After the last review, inside the write lock, the helper opens the
by-id path once and keeps that file open through the command and the GPT read-back:

- the open file must report the reviewed device number, or the write is refused (`conflict`);
- the helper reopens it with `O_EXCL` and closes it again: the kernel refuses that while the device is
  mounted (in any mount namespace), swap, an md or device-mapper member, or held by another `O_EXCL`
  opener;
- it scans the descriptor table of every thread of every other process, `/proc/<pid>/task/<tid>/fd`
  (a thread may have its own table after `unshare(CLONE_FILES)`, which `/proc/<pid>/fd` does not show;
  independent review, #239 round 3), at most 65,536 processes and 4,194,304 files in all, and
  refuses when one has the device or a related device open (a whole disk's partitions, or a partition's
  disk), naming the process. A process whose open files cannot be read, or an open file whose device
  cannot be checked for any reason other than having just closed (EACCES, EIO, ENOMEM), refuses the
  write. The scan is
  repeated up to three times, 300 ms apart, so a udev probe right after a table change does not refuse;
- sfdisk and mkfs.ext4 get that open file as their fd 3 and the path `/dev/fd/3`, never the by-id path,
  so a link that changes after the check cannot send the write to another disk.
- with the file still open, the whole review runs once more and its digest must equal the reviewed one,
  or the write is refused (`conflict`). A device number cannot pass to another disk while the device is
  held open, so this ties the pinned file to the reviewed identity, its uniqueness, the partition extent
  and the geometry; the pin's own check covers only the device number (independent review, #239).
- the directories the scan reads are walked 256 entries at a time, holding only the current batch, and
  refused as soon as a limit is passed. All passes and the waits between them share one 30 s deadline
  (`PinBudget`), and the broker's wait for an apply is the tool's own timeout plus `PinBudget` plus a
  margin, so a slow check cannot turn a finished write into a lost answer (#239 round 3).
- the digest includes the related devices (sorted), so a partition that appears before the review under
  the pin refuses the write instead of escaping the opener scan.
- after the command, the partition must still have the reviewed start and size (the extent); otherwise
  the outcome is uncertain, as for a changed identity.

This needs `CAP_SYS_PTRACE` and `CAP_DAC_READ_SEARCH` in the unit, which the first version of this ADR
withheld. `/proc/<pid>/fd` is mode 0500 and owned by the process's user, so listing it needs
`CAP_DAC_READ_SEARCH`, and each entry is ptrace-checked, so reading it needs `CAP_SYS_PTRACE`. Measured on
Debian 13 under the unit's sandbox: with both, all 453 open files on the guest were readable; with
`CAP_DAC_READ_SEARCH` alone, 449 were refused; with neither, the fd directories of every non-root
process were refused. They are used only for this scan; `~@debug` still denies the ptrace system calls,
and `ProtectHome`, `ProtectSystem=strict` and `InaccessiblePaths` still limit what the helper can read
or write. Recorded here for the council's security review.

Accepted residuals, stated so a later kind does not assume otherwise:

- A program that opens the disk after the scan, in the moment before the command starts, is not seen;
  sfdisk and mkfs.ext4 then open it themselves (mkfs.ext4 with `O_EXCL`).
- The rdev is checked again after the command and a change is reported as `uncertain`. Exit 0 is a
  success only while the disk still reports the reviewed identity itself and no other disk reports it; a
  disk that kept its device number but lost or shares that identity is `uncertain` (council S2-pin round 1).

Kinds that act on a stack (S2 and later) need a narrower rule: they may touch the stack they target, and
nothing else. Their amendment adds a protected list (`/etc/homelab-control/storage-protected`, readable by
the helper, unreadable means refuse) that names production pools, so a stack kind can never be aimed at
one. The first two kinds do not need it: they refuse every stack member.

The storagecap phase machine (identity strongest, rdev unchanged since plan, unmounted, no holders,
duplicate refusal) runs on the helper's fresh facts, and the stack label check runs after it.

### 5. Configuration ownership

The helper writes only lines it owns: an fstab line carries the mount option `x-homelab-control` (S4;
this replaces the `# homelab-control:<id>` comment proposed here, because a comment is a separate line
that an editor can separate from its entry, while an `x-` option is part of the entry and is ignored by
mount(8) and systemd), and only marked lines are changed or removed. Unmanaged lines are never rewritten. `mdadm.conf` and LVM metadata
are updated only through the tools themselves (`mdadm --detail --scan` append with a marker,
`vgcfgbackup`).

### 6. Broker side

The ops are `storage.apply.plan` (PrivNone) and `storage.apply.apply` (PrivNone, write, risk per kind).
Both reach the helper over its socket, like `storage.replace.*`.

- Plan calls review and returns the plan and digest, bound into the ADR 0011 plan token.
- Apply requires the token, the ADR 0018 sudo password step-up and, for destructive kinds, the typed
  serial.
- Scopes: the existing `storage.partition` and `ext4.format` for the first two kinds. New kinds use
  `storage.configure` for non-destructive kinds and `storage.destroy` for destructive kinds.
  Administrators hold all scopes (ADR 0018).
- **Locks.** The broker takes `storage-apply:<identity>` for the whole apply. The helper takes a host-wide
  write lock (`flock` in its runtime directory) for the check before the command, the command and the
  read-back, so one storage write runs at a time on the host whichever by-id alias names the disk. That
  lock belongs to the helper process, which runs in its own unit: if the broker restarts during a write,
  the lock is still held and a second write is refused. At start-up the broker records an intent without
  an outcome as interrupted (ADR 0011), and it is never retried. Later kinds add a per-stack lock (pool,
  VG, array).

The broker root templates `RootSfdiskGPT`, `RootSfdiskJSON` and `RootMkfsExt4` are removed: the broker can
no longer run sfdisk or mkfs. The API routes, the scopes (`storage.partition`, `ext4.format`) and the
request and response shapes are unchanged. The ops now have no broker privilege (`PrivNone`), like
`storage.replace.*`.

An apply asks the helper for a fresh review before it writes the journal intent: a disk that changed
since the plan is a conflict (HTTP 409) and nothing is journaled. Then the helper reviews once more
immediately before the command.

### 7. Long operations

Commands that start kernel work and return (`mdadm --grow`, `lvconvert`, `zpool scrub`, `btrfs balance`
in the background, `smartctl -t`) report success when the tool returns. Progress is read by the existing
read-only status ops. The helper never holds a request open for hours.

## Consequences

- One helper, one unit and one guard test (`TestStorageApplyHelperConfined`) cover all new storage writes. Each new
  kind is a planner, a grammar, tests and VM evidence, reviewed as an amendment.
- The helper starts with less device access than `hc-storage-replace` (no md, no `/dev/zfs`, no raw I/O
  capability). It is opt-in, holds no network, and runs only typed, re-planned, grammar-checked commands.
- A partition can now be formatted: the broker's inspector looked for `/sys/block/<partition>`, which does
  not exist, and refused every partition target.
- The broker's inspector checked holders on the whole disk only. A partition in use as an LVM physical
  volume or md member has its holder on the partition, so the disk passed. The helper checks every
  partition.
- Destructive tests run only on disposable VMs with virtual disks.

## Alternatives rejected

- **Device access in the main broker:** widens the sandbox of every op.
- **One helper per technology:** duplicate units and profiles with no added isolation, since the tools
  need the same device classes.
- **A generic "run storage command" op:** forbidden (no arbitrary shell; ADR 0001).

## C-3 review response (2026-12-22)

SENTINEL's C-3 review (`docs/storage/council/grok-C-3.md` on `docs/storage-C-3-adr0019`) found six gaps in
the Proposed text. Against the S1 implementation:

| Finding | Response |
|---|---|
| C-3-1 identity, TOCTOU | The digest is SHA-256 over kind, identity kind and value, by-id path, rdev and, for a partition, its start and size, plus sector size, disk size and the exact sfdisk script for `partition.gpt`; argv is fixed by kind and by-id path. Apply reviews again inside the host write lock immediately before the command, and inspects again after it. S2: the device is pinned (an open file checked against the reviewed rdev, an `O_EXCL` probe, a scan of other processes' open files) and the command writes that file as `/dev/fd/3` (section 4). Also S2: the helper reads the disk's own identity back from sysfs and refuses one the disk does not report or another disk also reports (section 4). The UI asks for the serial on the disk label before a write. Multi-disk kinds confirm each disk's label serial. |
| C-3-2 protected devices | Section 4: stack labels are read from the device, so `tank`-style pool members refuse without a list; partitions are walked for mounts, swap, holders and labels. The protected list is required for stack kinds and comes with them. |
| C-3-3 argv grammar | Exactly three argv forms; the only operand is a by-id path under `/dev/disk/by-id/` (so never a leading dash), after `--`. Stdin exists only for the GPT write and is the planner's script, which is in the digest. No caller path or option. |
| C-3-4 sandbox | The unit is narrower than `hc-storage-replace` (section 1). `TestStorageApplyHelperConfined` pins it. |
| C-3-5 locks | The host write lock belongs to the helper process and survives a broker restart while a write runs. sfdisk and mkfs finish when they exit; no kernel work continues. Persisted locks across helper exit, and a whole-journal recovery scan, are required for long-running kinds (section 7) and come with them. |
| C-3-6 partial failure | Each S1 kind is one command plus a read-only read-back. Any failure is `uncertain`, never retried, never undone. Kinds with more than one command journal each command before it runs (S2 requirement). |


### Independent review of S2 part 1, round 2 (Codex, 2026-12-23)

- **One partition grammar.** A by-id path ends in `-part` and 1-999 without a leading zero, or in no
  partition suffix at all. `-part0` and `-part01` are refused by the grammar, by the helper's name check
  (before a name could be read as a whole disk) and by the frontend, which offers no such name.
- **A write's result is known or the disk is gated.** The page accepts an apply answer only when it is a
  complete outcome (`succeeded`, `failed` or `uncertain` with a message). A cut-off, empty or unknown
  answer, a lost answer, any server error after the request left, and an explicit `uncertain` all set
  one per-disk gate: no new review of that disk, by any write form (partition, format, mount, unmount,
  LVM create), until the person says they have checked it. An LVM create gates every disk it names. The gate is kept in the tab's session storage (the message only), so editing the
  proposal, selecting another disk and coming back, or reloading, keeps it. The banner says whether
  the storage view has been read again, is being read, or failed to be read.

## Persistent mounts (S4, 2026-12-22)

Kinds `fs.mount.ext4` and `fs.unmount`, broker ops `storage.mount.*` and `storage.unmount.*`, scope
`storage.mount` (implied by nothing; partition and format do not grant it). Risk is `disruptive`: nothing
is erased, but apply needs the sudo step-up (ADR 0018).

- **Mount point.** One to three plain names under `/mnt` or `/srv` (`ValidMountPath`); every existing
  component must be a real directory, not a link, and every directory above the mount point must be owned
  by root and writable by no one else (so no user can swap it); the last may be missing (the helper creates
  it and sets 0755 through the new directory's descriptor) or an empty directory that is not a mount point.
  Only end-of-directory proves it empty; a read error refuses. Nothing else is accepted.
- **Filesystem.** The helper reads the ext4 superblock itself (magic and UUID at offset 1024) and refuses a
  zero UUID. The device passes the same gate as a format (block device, unmounted, no holders, identity
  read back from sysfs, no storage label). `/dev/disk/by-uuid/<uuid>` must lead to the reviewed device:
  a clone of the filesystem on another disk is refused, since systemd mounts by that link.
- **fstab.** Refused when any line already names the path, the UUID, or (resolved through
  `/dev/disk/by-*`) the same device. The added line is
  `UUID=<uuid> <path> ext4 defaults,nofail,x-systemd.device-timeout=10s,x-homelab-control[,ro] 0 2`:
  a missing disk does not stop the boot. The digest covers the SHA-256 of the whole table, so any edit
  between review and apply is a conflict. The write (`safefile.Replace`, shared with hc-mergerfs-apply)
  holds an exclusive flock on `/etc`, replaces the table only if it still holds the content the helper
  planned against, keeps its mode and owner, and copies the old table to `/etc/fstab.hc-storage-bak` with
  mode 0600. An edit by anyone during the operation is never overwritten.
- **Mounting.** systemd mounts, not the helper: `systemctl daemon-reload`, then
  `systemctl start -- <unit>` where the unit is `systemd-escape --path --suffix=mount` of the path
  (`MountUnit`, tested against systemd's own output). The grammar admits only `daemon-reload` and
  `start`/`stop` of a mount unit under `mnt-` or `srv-`; `systemctl` never receives the pinned device.
  The helper keeps `@mount` denied. The unit gains `ReadWritePaths=/etc /mnt /srv` (guard-pinned).
- **Read back and rollback.** Just before the start the helper checks the mount point and the UUID link
  again. After the start it reads mountinfo: exactly one mount at the path, with the reviewed device
  number, type ext4 and the requested read-only flag; then the disk must still report the reviewed
  identity, unshared. Otherwise it stops the unit, and only once nothing is mounted there restores the
  table (only if it still holds the helper's own version), reloads, and removes a directory it created.
  The result is `failed` only when nothing was mounted and every step of the rollback succeeded; a wrong
  mount, or any rollback step that failed, is `uncertain`.
- **Unmount.** Removes only a line carrying `x-homelab-control` (refuses a foreign line or two lines for
  the path). Whatever is mounted at the path must be the filesystem the line names (its source resolves to
  the mounted device, type ext4); a filesystem mounted over it by hand, or stacked mounts, are refused, and
  the mount state is part of the digest. It stops the unit first and changes the table only when nothing
  is mounted at the path, so a busy mount fails with fstab unchanged. A `systemctl stop` error is checked
  against mountinfo: still mounted is `failed`, anything else `uncertain`. The directory and the data are
  kept.
- **Residuals.** systemd's mount runs as PID 1, outside the helper's sandbox. `daemon-reload` reloads every
  unit, as `systemctl daemon-reload` always does. Mounting can write to the disk (ext4 replays its
  journal, even read-only); the plan says so. Between the last UUID check and systemd's mount another
  device could take the UUID link; the read back then reports `uncertain`. ext4 only; other filesystems
  and network mounts are separate amendments.

### Independent review of the mount kinds, round 2 (Codex, 2026-12-23)

- **A refusal before the start never stops a mount.** A failed `daemon-reload`, a changed mount point,
  a moved UUID link or a duplicate UUID found before `systemctl start` only restores the table, reloads
  and removes the directory the helper made; `systemctl stop` runs only after a start was attempted, so a
  filesystem someone mounted at the path meanwhile stays mounted. The final mount point check also
  requires the directory to exist.
- **A timed-out systemctl is `uncertain`.** A `start` or `stop` that ran past its 30 s budget may still
  complete in systemd, so it is never reported as `failed`, even when the mount state looks unchanged or
  the rollback succeeded.
- **Every other device is checked for the UUID** at review and again just before the start
  (`UUIDHolders`): each non-empty block device's superblock, or, for a device the sandbox cannot open,
  udev's probe record. The scan fails closed: a device whose size cannot be read, or that has neither a
  readable superblock nor a udev record, refuses (`unavailable`).
- **The unmount digest binds the very mount reviewed**: its mount ID, device, root, type and read-only
  flag. A remount between review and apply is a conflict, and a bind mount of part of the filesystem
  (root not `/`) is refused as not the line's mount.
- **fstab writes.** `safefile.Replace` waits at most 10 s for the directory lock (`unavailable`
  otherwise), and compares the table once more just before the rename. A program that edits fstab
  without the lock can still change it between that compare and the rename (one system call); that is
  the residual. A rollback restores the table without overwriting the backup the forward change wrote.
  hc-mergerfs-apply's rollback removes or restores fstab only while it still holds its own change, under
  the same lock, and reports when it could not.
- **Mount point.** The helper records the identity (device and inode) of a directory it creates and
  removes it only while the path is still that directory. A directory created and then not set up is
  removed again at once; if that fails the result is `uncertain`, never "nothing was changed".
- **Journal (C-3-6).** Each step of a mount or unmount (mkdir, the fstab change, each systemctl call,
  rmdir) is written to the helper's journal before it runs.
## XFS and Btrfs (S4, 2026-12-22)

Kinds `fs.mkfs.xfs` and `fs.mkfs.btrfs`, reached through the existing broker op `ext4.format.*` and route
`/api/v1/ext4/format/*` with a new `filesystem` field (`ext4`, `xfs`, `btrfs`; absent means ext4). The op
and route keep their names to leave reviewed callers alone. Scope and risk are unchanged: `ext4.format`,
`destructive`, step-up.

- **Argv.** `mkfs.xfs -q -- <by-id>` and `mkfs.btrfs -q -- <by-id>`, run on the pinned device as
  `/dev/fd/3` like ext4. No `-f`: both tools refuse a device that holds a filesystem. Btrfs is a
  single-device filesystem here; multi-device Btrfs stays with the `btrfs.*` kinds.
- **Existing filesystem.** The review reads the ext4, XFS and Btrfs superblocks and refuses an XFS or Btrfs
  format over any of them. Without this the tool would refuse at apply and the outcome would read
  "uncertain" although nothing was written. ext4 keeps overwriting, as reviewed for S2; the page warns.
- **Token binding.** Each filesystem is its own helper kind and the state digest names the kind, so a
  token reviewed for one filesystem cannot format another (tested).
- **Tooling.** `mkfs.xfs` (package xfsprogs), `mkfs.btrfs` (btrfs-progs; btrfsprogs on SUSE), trusted
  paths only. A missing tool is refused at review with the package name.
- **Mounts.** `fs.mount.ext4` now reads the filesystem itself: ext4 at 1 KiB (magic 0xEF53), XFS at 0
  (`XFSB`), Btrfs at 64 KiB (`_BHRfS_M`). Exactly one signature must be present with a non-zero UUID; two
  (a disk reformatted without wiping) are refused, because which one mounts is then the kernel's choice.
  The fstab line names the detected type with fsck pass 2 for ext4 and 0 for XFS and Btrfs, whose fsck
  programs do nothing at boot. The wire kind keeps its name.
- **Single-device Btrfs is a filesystem, not a member.** The storage-label check treats a Btrfs superblock
  as a stack member only when its device count is not one; a multi-device Btrfs is still refused for every
  kind. So ext4 may now overwrite a single-device Btrfs as it overwrites XFS (the page warns), and such a
  Btrfs mounts like the others (found by the first VM run, which refused the mount).
- **Read-back type.** The after-mount check and the unmount's check of what is mounted compare the
  mountinfo type with the type the fstab line names (ext4, xfs or btrfs), not with ext4.
- **Btrfs device numbers.** mountinfo gives a Btrfs mount an anonymous device number, so the busy check
  and the after-mount check also resolve the mount source (`/dev/...`) to its device. Without this a
  mounted Btrfs disk looked unmounted at review (the C-3-1 exclusive open still stopped a write), and every
  Btrfs mount was rolled back as "did not show the reviewed disk" (found by the second VM run, Ubuntu).
- **Missing tool.** A missing mkfs tool is refused at review as unavailable with the package that provides
  it, before the disk is read (found by the first VM run: Debian 13 ships without xfsprogs and btrfs-progs).
- **Audit.** Broker and API audit add `fs=<name>`; any other caller text is kept out.
- **Guard.** Every `mkfs.*` name is confined to the helper's files, not only `mkfs.ext4`.

### Independent review of XFS and Btrfs (Codex, 2026-12-23)

- **One device per filesystem UUID.** The fstab line names the filesystem UUID, and udev links one of the
  devices that carry it, so a cloned disk could be mounted in place of the reviewed one, now or at boot.
  Review and the last check before `systemctl start` list every block device in `/sys/class/block` that
  carries the UUID. Each device is checked two ways: the UUID udev recorded when it probed the device
  (`/run/udev/data`, from which the by-uuid links are built) and the device's own ext4, XFS and Btrfs
  superblocks. The helper's `DevicePolicy=closed` sandbox does not let it open every kind of device (loop,
  md, optical), so for those devices udev's record is the only check; no new device access was added. A
  device of size 0 is skipped. Any other read error refuses. Only the reviewed device may carry the UUID;
  otherwise the mount is refused (`conflict`), and before the start it rolls back with nothing mounted.
  A copy that appears after the start is outside this check (accepted residual). The post-mount check
  still compares the mounted device with the reviewed one.
- **Device numbers.** Only a Btrfs line with an anonymous device number (major 0) is resolved through its
  mount source. For ext4, XFS, and Btrfs on a real device number, field 3 of mountinfo is authoritative,
  whatever the source path now leads to. `MountedAt` is tested against synthetic mountinfo for a Btrfs
  mount with a matching source, a missing source and an XFS mount whose source now leads elsewhere.
- **Review text.** The plan names the detected filesystem and the requested access ("Mount this XFS
  filesystem read-only at ..."), says what that access allows, and says that the filesystem replays its
  journal or log on mount if it was not cleanly unmounted, even for a read-only mount.
- **Tests.** The apply-time refusal of an XFS or Btrfs format is tested from a real digest of a blank
  disk, with an ext4, XFS or Btrfs signature appearing before the apply and while the disk is pinned.
- **Audit.** The API audit names only `ext4`, `xfs`, `btrfs` (or none, meaning ext4) and the identity kinds
  `wwn`, `nvme-uuid` and `serial`; anything else is recorded as `invalid args`.

#### Round 2 (Codex, 2026-12-23)

- The UUID scan fails closed (see the mount kinds' round 2): a device whose size cannot be read, or that
  has neither a readable superblock nor a udev record, refuses. A device the sandbox cannot open is judged
  by udev's probe record alone.
- A duplicate UUID found before `systemctl start` only undoes the table and the directory; no `stop`
  runs, so a filesystem someone mounted at the path meanwhile stays mounted. The regression asserts the
  exact commands run (two reloads, no start, no stop) with a foreign mount appearing during the scan.
- OpenAPI describes mounts of ext4, XFS and Btrfs, the duplicate-UUID conflict, and the empty
  `filesystem` default of a format.

## LVM RAID volume groups (S3, 2026-12-22)

Kind `lvm.raid.create`, broker ops `storage.lvm.create.*`, scope `storage.lvm` (implied by nothing). Risk is
`destructive`: every named disk is erased; apply needs the sudo step-up and the confirmation `format`
(plus `lvm-writeback` for a writeback cache). This is the owner's reference configuration: RAID6 over the
data disks with one SSD as a cache.

- **Disks.** 2 to 16 whole disks named by whole-disk by-id paths (no `-partN`), plus an optional cache disk.
  Each passes the format gate (block device, identity read back from sysfs, unmounted, no holders, no
  storage label, so an existing PV, md or ZFS member is refused) and must have no partitions. Profile
  minimums follow lvmraid(7): raid1 2, raid5 3, raid6 5, raid10 4 and even. The UI types the label serial
  of every erased disk (C-3-1).
- **Names.** Volume group and volume are `^[a-z][a-z0-9_]{0,30}$` without the parts LVM reserves; an
  existing group of the same name is a conflict. The group carries the tag `homelab-control`; later kinds
  act only on tagged groups.
- **Size.** The helper computes each disk's extents as `(size − 1 MiB) / 4 MiB` (pvcreate's default data
  offset, `-s 4m`) and the volume's extents with the capacity model (C-1, verified against real LVM on
  Debian 13 and Ubuntu 26.04). The digest covers every disk's identity, path, rdev and extent count, the
  names, profile, cache mode and the existing group names.
- **Commands.** One trusted `lvm` binary; every command that writes carries
  `--devices <the reviewed disks>`, so LVM cannot touch another device whatever its filter or devices file
  says. The grammar pins each form; `--yes` appears only on pvcreate, lvcreate and lvconvert (LVM's
  prompts to wipe an old signature or the cache volume, which the person already confirmed); `-ff`,
  `--force`, `--nosync` and `--config` never appear. Order: pvcreate, vgcreate, read the PVs back (group and
  extent count per disk, matched by device number), add the PVs to `/etc/lvm/devices/system.devices` with
  `lvmdevices --adddev` when `lvmconfig` reports `use_devicesfile=1` (commands run with `--devices` do not
  add them, and the group would not activate at boot), lvcreate `--type <profile>` with the computed
  extents; with a cache: pvcreate, vgextend, lvcreate of the whole SSD as `<lv>_ssd`, lvconvert
  `--type cache --cachevol --cachemode writethrough|writeback`. Then the volume is read back (segment
  type, exact size, cache mode).
- **Pinning.** Every disk is held open and checked for other openers (section 4) for the whole apply;
  LVM opens the devices by path itself, so the pins are not passed as fds.
  With every disk pinned, the whole review runs again and must match, or nothing is written.
- **Identity after the write.** After the logical volume reads back, each disk is inspected again: it must
  keep its device number, still report the reviewed identity itself, and no other disk may report it.
  Otherwise the result is `uncertain` (council S2-pin round 1, carried to LVM).
- **Partial failure.** Each command is logged to the journal before it runs (C-3-6). The helper stops at
  the first failure and reports `uncertain` with the commands that succeeded; nothing is rolled back,
  because removing a half-made group is itself destructive. Recovery is to inspect with pvs, vgs and lvs.
  A reviewed `lvm.vg.remove` of a tagged group is the planned cleanup path.
- **Sandbox.** The unit gains `DeviceAllow=block-device-mapper rw`, `/dev/mapper/control rw` and
  `ReadWritePaths=-/run/lvm -/run/lock/lvm -/run/dmeventd-server -/run/dmeventd-client` (guard-pinned).
  `/etc/lvm` is covered by `/etc`. The sandbox cannot load kernel modules, and LVM refuses a RAID or cache
  volume whose device-mapper target is not loaded (VM finding: "raid6: Required device-mapper target(s) not
  detected"). So the unit's one command outside the sandbox is the fixed
  `ExecStartPre=-+/usr/sbin/modprobe -q -a dm-raid dm-cache dm-cache-smq` (guard-pinned; a kernel without
  them fails only the LVM kinds). `LimitMEMLOCK=128M` lets LVM lock its memory while a device is suspended
  (the 8 MiB default made lvconvert warn `mlock failed`). A failing tool's stderr is written to the journal
  as one bounded, printable line.
- **Residuals.** The initial RAID sync runs in the kernel after lvcreate returns; redundancy is complete
  only when it finishes (the plan says so). Broker locks are per group name; the helper's host-wide lock
  and its review at apply serialise against writes to the same disks. A filesystem on the volume and its
  mount are separate steps. On a host that uses LVM's devices file, `vgs` lists only groups on listed
  devices, so a same-named group on an unlisted disk is not seen at review (LVM then holds two groups of
  one name and refuses to activate either by name); the VM evidence records each distribution's
  `use_devicesfile` default.

### Independent review of the LVM kind (Codex, 2026-12-23)

- **Roles in the token.** The review digest names the number of data disks, whether there is a cache and
  each disk's role (`data` or `cache`). A token reviewed for three RAID1 data disks cannot be applied as
  two data disks plus a cache, nor the other way round (tested both ways).
- **Paths between commands.** LVM opens each disk by its by-id path, not through the pin. Before every
  LVM command the helper checks that each path still leads to the device held pinned. A relinked path
  stops the run before that command: `failed` with nothing written when it is the first command,
  otherwise `uncertain` with the commands already done. The pins keep the reviewed devices' numbers from
  passing to other disks, so this check rules out relinking at each command boundary. The gap between
  the check and LVM's own open stays, like the gap between the opener scan and the command (accepted
  residual).
- **Blank disks.** The helper itself refuses a disk with a filesystem or header in its first 1 MiB: ext2/3/4,
  XFS, Btrfs, LUKS, swap, ISO 9660, a GPT, or an MBR/boot sector (FAT and NTFS have one). A read error
  counts as not blank. The check runs at review and again under the pins, so a signature written in
  between refuses the apply with nothing written.
- **Cache PV and devices file.** The data disks are added to the devices file once they read back as PVs
  in the group; the SSD only after its own pvcreate and vgextend and once it reads back with its device
  number, group and extents. With a devices file, the helper finally lists PVs without `--devices`, as
  LVM finds them at boot, and every reviewed disk must be there; otherwise the outcome is `uncertain`.
- **RAID under the cache.** The read-back uses `lvs -a`. For a cached volume the cache LV must sit on
  `<lv>_corig`, the cache volume `<lv>_ssd_cvol` must lie on the reviewed SSD, and `<lv>_corig` must have
  the reviewed RAID type and size. For every volume each RAID image must lie on a reviewed data disk of
  its own, with one image per data disk. The names and the `devices` format were taken from the Debian
  and Ubuntu VM evidence of the S3 runs.

### Independent review of the LVM kind, round 2 (Codex, 2026-12-23)

- **The SSD is checked again before it is written.** It waits untouched while the data side is built, so
  just before its `pvcreate` it is pinned again (exclusive probe and open-file scan) and reviewed again as
  at the start: same device number, identity and size, no partitions, holders or mounts, still blank. A
  change stops the run as `uncertain`, with the SSD untouched.
- **Blank means blank to udev too.** After the helper's own read of the first 1 MiB (now also F2FS,
  ReiserFS, JFS and bcache), the disk's udev probe record must exist and name no filesystem type
  (`ID_FS_TYPE`) or partition table (`ID_PART_TABLE_TYPE`); blkid knows far more formats than a fixed
  list. A disk with no udev record is not taken as blank.
- **Read back accounts for every LV.** `lvs -a` must list exactly the LVs the plan creates, each once: the
  RAID LV built from `<raid>_rimage_0(0)…_rimage_<n-1>(0)` in order, each image linear with
  `size / data stripes` bytes and on one reviewed data disk of its own together with its `_rmeta_` LV,
  and for a cache the cache LV over the RAID LV with its cache volume on the SSD. The fixtures follow the
  real `lvs -a` output recorded on the Ubuntu VM.
- **lvmconfig.** Only `use_devicesfile=1` or `use_devicesfile=0` is accepted; any other answer stops the
  run as `uncertain`, so it never turns the devices-file checks off.
- **Deadlines nest.** `LVMBudget` counts the open-file check of every disk (and the SSD's second); the
  broker op waits 27 minutes, the broker client 28, and every storage write handler (format, partition,
  mount, unmount, LVM) extends its HTTP write deadline past the client's, so a long write's outcome is not
  cut off by the server's 120 s write timeout. The unit's `TimeoutStartSec` is 30 minutes. A guard test
  checks the chain.
- **Guard.** The unit must carry every directive LVM needs (device rules, run-time paths, the module load,
  `LimitMEMLOCK`), not only no others.
- **Not changed: the check-to-open gap of the LVM operands.** LVM opens each disk by its by-id path. The
  helper checks before every command that each path still leads to the device it holds open, but a link
  can still change between that check and LVM's own open. This is the residual this ADR already accepts
  (section 4) and the open council item on exclusive access; binding the operands to the pinned device
  (for example `/dev/block/<maj>:<min>`) needs evidence from real LVM on a disposable VM before it can
  replace the by-id operands, and is referred to the council.
