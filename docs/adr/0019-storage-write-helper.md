# ADR 0019: Storage write helper (`hc-storage-apply`)

- **Status:** Proposed (2026-12-21). Implementation authorized: owner 2026-12-21, "storage writes will
  rely on the sudo from before" (`docs/m2/OWNER-DECISIONS.md`). Acceptance, production activation and
  stable release remain owner decisions.
- **Builds on:** ADR 0001 and 0008 (broker), ADR 0011 (write framework), ADR 0018 (sudo password step-up,
  PR #233), ADR 0008 Amendment 21 (`hc-storage-replace`, the pattern reused here).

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
which keep their working helpers. The unit reuses the `hc-storage-replace` sandbox and widens it only
where a capability needs it:

- `PrivateDevices=no`, `DevicePolicy=closed`, `DeviceAllow` read-write for `block-sd`, `block-blkext`,
  `block-virtblk`, `block-md`, `block-device-mapper` and `/dev/zfs`, plus `/dev/mapper/control` (LVM
  and dm need it).
- `CAP_SYS_ADMIN` and `CAP_SYS_RAWIO` bounding and ambient. No network (`PrivateNetwork=yes`).
- Mount actions need `@mount`, so it is not removed from the system-call filter. All other groups stay
  denied as in `hc-storage-replace`.
- `ReadWritePaths` limited to `/etc/fstab` (managed lines only, section 5), `/etc/lvm/{archive,backup}`,
  `/etc/zfs`, `/etc/mdadm`, and `/run`.
- Opt-in through `/etc/homelab-control/storage-apply.enabled`, as for the other helpers. No `[Install]`.
- An AppArmor profile like `hc-storage-replace`'s, with the tool list below.

### 2. Protocol

`storageapply.Request{version, mode: review|apply, action, digest, confirm}`. `action` is a tagged union
`{kind, params}` with one typed params struct per kind. Unknown fields are refused. There is no argv,
path or option string from the caller.

On **every** request the helper:

1. reads fresh evidence: `lsblk` signatures and the technology report through `storageprobe`, and the
   storage graph through `storageinfo`;
2. re-plans the action with a pure planner (`internal/storageapply/<kind>.go`), which returns the checks,
   the commands from that kind's closed grammar, and the expected post-state;
3. computes `digest = sha256(version, action, device evidence, commands)`.

`review` returns the plan and the digest. `apply` re-plans, and runs only when the plan passes, the digest
equals the reviewed one and, for destructive kinds, `confirm` is the target disk's label serial (owner
2026-11-07: type-confirm the label serial). It runs the commands in order and stops at the first non-zero
exit, a timeout or an error. It then reads the state back and compares it with the expected post-state.
A command that ran and was not confirmed by read-back is reported as `uncertain`, never retried.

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
| `fs.mkfs` (ext4 moved; then xfs, btrfs, f2fs, exfat, vfat, ntfs by capability) | mkfs.* | yes |
| `fs.mount`, `fs.unmount`, `fs.fstab` | mount, umount, findmnt | no |
| `lvm.pv`, `lvm.vg`, `lvm.lv` (linear, striped, raid0/1/4/5/6/10, thin), `lvm.cache`, `lvm.writecache`, `lvm.extend`, `lvm.scrub`, `lvm.repair`, `lvm.pvmove`, `lvm.convert` | pvcreate, vgcreate, vgextend, lvcreate, lvconvert, lvextend, lvchange, pvmove, vgcfgbackup | create on blank disks yes; others per kind |
| `zfs.pool`, `zfs.dataset`, `zfs.snapshot`, `zfs.scrub`, `zfs.add`, `zfs.expand` | zpool, zfs | per kind |
| `md.create`, `md.grow`, `md.check`, `md.spare` | mdadm | per kind |
| `btrfs.mkfs`, `btrfs.device`, `btrfs.balance`, `btrfs.scrub`, `btrfs.subvolume` | mkfs.btrfs, btrfs | per kind |
| `smart.selftest` | smartctl -t short/long, -X | no |
| `device.eject` | umount, cryptsetup close, sysfs `delete` | no |

### 4. Protected devices

The planner refuses, as a check that cannot be acknowledged away:

- any device backing `/`, `/boot`, `/boot/efi`, `/usr`, `/var`, swap or the Homelab Control state
  directory;
- any device that is mounted, or has holders, unless the kind acts on that stack itself (for example
  `lvm.extend` on a VG's own PV);
- any member of an imported ZFS pool, an active md array or an in-use VG, unless the kind targets that
  pool, array or VG;
- any device listed in `/etc/homelab-control/storage-protected` (one by-id, WWN or pool/VG name per line).
  The package ships this file empty. Installers on hosts with production pools add them.

The storagecap phase machine (identity strongest, rdev unchanged since plan, unmounted, no holders,
duplicate refusal) runs on the helper's fresh facts.

### 5. Configuration ownership

The helper writes only lines it owns: an fstab line carries a `# homelab-control:<id>` marker, and only
marked lines are changed or removed. Unmanaged lines are never rewritten. `mdadm.conf` and LVM metadata
are updated only through the tools themselves (`mdadm --detail --scan` append with a marker,
`vgcfgbackup`).

### 6. Broker side

The ops are `storage.apply.plan` (PrivNone) and `storage.apply.apply` (PrivNone, write, risk per kind).
Both reach the helper over its socket, like `storage.replace.*`.

- Plan calls review and returns the plan and digest, bound into the ADR 0011 plan token.
- Apply requires the token, the ADR 0018 sudo password step-up and, for destructive kinds, the typed
  serial.
- Scopes: `storage.configure` for non-destructive kinds, `storage.destroy` for destructive kinds.
  Administrators hold all scopes (ADR 0018).
- **Locks persist.** Each apply takes a lock per device identity and per stack (pool, VG, array) and
  records it in the journal's intent. At start-up, an intent without an outcome keeps its locks held, and
  the storage UI shows the operation as interrupted until an administrator reviews it. Concurrent
  replacements and expansions on one stack are refused.

The old root templates `RootSfdiskGPT` and `RootMkfsExt4` and their broker ops are removed once their
kinds land in the helper. The read-back template `RootSfdiskJSON` moves with them.

### 7. Long operations

Commands that start kernel work and return (`mdadm --grow`, `lvconvert`, `zpool scrub`, `btrfs balance`
in the background, `smartctl -t`) report success when the tool returns. Progress is read by the existing
read-only status ops. The helper never holds a request open for hours.

## Consequences

- One helper, one unit, one AppArmor profile and one guard test cover all new storage writes. Each new
  kind is a planner, a grammar, tests and VM evidence, reviewed as an amendment.
- The helper has wider device access than `hc-storage-replace` (device-mapper read-write, `@mount`). It
  is opt-in, holds no network, and runs only typed, re-planned, grammar-checked commands.
- Destructive tests run only on disposable VMs with virtual disks.

## Alternatives rejected

- **Device access in the main broker:** widens the sandbox of every op.
- **One helper per technology:** duplicate units and profiles with no added isolation, since the tools
  need the same device classes.
- **A generic "run storage command" op:** forbidden (no arbitrary shell; ADR 0001).
