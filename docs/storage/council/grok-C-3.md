# C-3 security and data-integrity review of ADR 0019

- **Reviewer:** SENTINEL (security review only).
- **Base:** `6b080baf539893fb1a68ea19562a50dd769f6093` on `docs/storage-C-3-adr0019`.
- **Subject:** `docs/adr/0019-storage-write-helper.md`, status **Proposed** (2026-12-21).
- **Owner line checked:** `docs/m2/OWNER-DECISIONS.md` lines 626–639. Storage writes may be implemented and tested on disposable VMs. That line does not accept this ADR, activate production, or authorize a stable release.
- **This review:** does not accept ADR 0019, does not grade it, and does not authorize production or a stable release. INSPECTOR is also Grok and must not grade this review. A Grok review of a design is not cross-provider acceptance. High-risk storage writes still need an independent review from another provider before acceptance.
- **Not done:** no implementation, no merge, no push, no install, no new dependency, no host-disk test, and no test of the `tank` pool.

## Result

Six confirmed design gaps. No speculative defect is promoted to confirmed. The helper is not built yet, so these are gaps in the Proposed text and in the code the text says it reuses. They are not observed writes against a disk.

| ID | Area | Severity | Status |
|---|---|---|---|
| C-3-1 | Device identity and TOCTOU | High | Confirmed |
| C-3-2 | Protected-device policy | High | Confirmed |
| C-3-3 | Argv grammar | High | Confirmed |
| C-3-4 | Helper sandbox | High | Confirmed |
| C-3-5 | Lock persistence | High | Confirmed |
| C-3-6 | Partial-failure recovery | High | Confirmed |

The wider device access in section 1 (device-mapper read-write, `@mount` left allowed) is an accepted residual of this Proposed ADR, stated again in Consequences. It is context for C-3-4. It is not a separate defect.

## C-3-1. Device identity and TOCTOU

- **Severity:** High.
- **Status:** Confirmed.
- **Section:** ADR 0019 section 2 (protocol, digest and confirm) and section 4 (the storagecap sentence). Kind table in section 3 for `device.eject`.
- **Evidence:**
  - Section 2 defines `digest = sha256(version, action, device evidence, commands)` and does not say which evidence fields are hashed.
  - Section 2 requires `confirm` to be "the target disk's label serial" for destructive kinds. The phrase is one disk.
  - Section 3 marks `device.eject` (umount, `cryptsetup close`, sysfs `delete`) as not destructive, so the serial confirm does not apply.
  - `storagecap.DigestDevices` hashes sorted `kind:value` only (`backend/internal/storagecap/op.go` lines 104–115). `Strongest` is only `wwn`, `nvme-uuid`, or `serial` (`backend/internal/storagecap/claim.go` lines 20–23). `identityBlock` refuses a kernel name, a weaker kind, or an empty value (`op.go` lines 166–182). Confirm refuses a missing or mismatched observed digest (`op.go` lines 393–400) and an rdev change (`op.go` lines 296–298).
  - `Advance` does not stat a device (`op.go` lines 332–336). The helper must supply the facts, and section 4 does not say a non-empty `Block` refuses apply.
  - Section 4 also allows a mounted device or a device with holders when the kind acts on that stack. `preflightBlock` refuses every mounted device and every device with holders, with no kind exception (`op.go` lines 303–308). Both sentences cannot be implemented as written.
  - `hc-storage-replace` opens the new disk with `O_RDONLY|O_EXCL` and closes that fd before any command (`backend/cmd/hc-storage-replace/inspect.go` lines 33–48 and the close after the end-of-disk read). ADR 0019 does not require even that probe, and the probe does not hold the device until exec.
  - The serial compare in the replace helper is one new disk (`backend/cmd/hc-storage-replace/main.go` line 149). ADR 0019 copies that shape. `storagecap` already has separate extra-confirm kinds for format, partition, pool remove, parity reshape, and filesystem shrink (`claim.go` lines 29–42). ADR 0019 does not bind those kinds to apply.
- **Expected:** The digest names the strongest identity of every disk the plan can destroy, plus each rdev, plus the exact command list. Apply refuses unless those match a fresh observation and `storagecap` returns no `Block`. Identity and rdev are checked again immediately before each exec. A plan that destroys more than one disk requires the label serial of each of those disks. Sysfs `delete` is destructive. A kind that is allowed to touch a mounted stack still cannot skip the identity and rdev checks.
- **Observed:** "Device evidence" is unnamed. Confirm is one serial on one disk. `device.eject` skips that confirm. The mount exception contradicts the phase machine the same section says to run. Nothing in the ADR holds or re-checks the device across the gap between the check and the write.

## C-3-2. Protected-device policy

- **Severity:** High.
- **Status:** Confirmed.
- **Section:** ADR 0019 section 4. Owner constraint in `docs/m2/OWNER-DECISIONS.md` lines 636–639 (protected-device refusal stays; never test host disks or the `tank` pool).
- **Evidence:**
  - Section 4 refuses a device "backing" `/`, `/boot`, `/boot/efi`, `/usr`, `/var`, swap, or the Homelab Control state directory. It does not require walking partitions, holders, and mapper descendants to those mountpoints. A whole-disk partition write can miss a protected mount that sits on a partition.
  - The same section refuses members of an imported ZFS pool, an active md array, or an in-use VG unless the kind targets that pool, array, or VG. A kind aimed at `tank` is therefore allowed by this exception. `tank` is not named.
  - `/etc/homelab-control/storage-protected` ships empty. Production pools are added by installers. There is no rule that a missing, empty, or unreadable file fails closed, and no rule that the helper stays off until that file has been reviewed on a host that has a production pool.
  - `DevicePreflight` has no protected-mount, tank, or membership field. The comment above it says host-root, boot, tank, and md/ZFS/LVM/btrfs membership are later helper facts (`op.go` lines 51–61). The phase machine section 4 points at cannot see this policy.
  - The reused replace unit sets `InaccessiblePaths=-/etc/homelab-control` (`packaging/common/homelab-control-storage-replace@.service` line 59). Section 1 says the new unit reuses that sandbox and lists widenings only. The denylist file is inside a directory the reused sandbox makes inaccessible. `ConditionPathExists` on the replace unit (line 5) is evaluated by systemd outside the service namespace, so an enable file does not prove the process can read `/etc/homelab-control`.
- **Expected:** Refuse a disk when the disk itself, any partition, any holder, or any mapper descendant backs a protected mount or swap. Do not let "this kind targets that pool" skip the protected-mount rule or the identity check. On a host with a production pool, the denylist names that pool before the helper can run, and an unreadable denylist fails closed. The helper process can read that file. `tank` stays out of destructive tests, as the owner line already says.
- **Observed:** The mountpoint list has no required walk. The membership exception opens the named pool. The shipped denylist is empty. The sandbox the ADR reuses hides the directory that holds the denylist, and nothing says an unreadable denylist fails closed.

## C-3-3. Argv grammar

- **Severity:** High.
- **Status:** Confirmed. This is a missing cross-kind contract. No per-kind grammar is specified yet, and section 3 defers each kind to a later amendment. That deferral does not supply the rules below.
- **Section:** ADR 0019 sections 2 and 3.
- **Evidence:**
  - Section 2: there is no argv, path, or option string from the caller.
  - Section 3: `ValidArgv` runs before every exec; binaries come from `storageprobe.SecureToolPath`; the environment is fixed; output is capped; `--force`, `-f`, `--yes`, `-y`, and `--test` are refused unless a kind grammar names that flag with a reason. Device arguments are by-id, `/dev/mapper`, `/dev/md`, or pool/VG/LV names. Kernel names are refused.
  - The same table needs paths for `fs.mount`, `fs.fstab`, and sysfs `delete`. Section 3 has no path grammar.
  - Section 3 does not say what stdin is. `sfdisk` is the first kind and reads a script on stdin in ordinary use. The ADR neither forbids stdin nor defines a planner-owned script.
  - Section 3 does not reject a name that starts with `-`, and it does not require `--` before operands. Pool, VG, and LV names are caller-influenced through typed params.
- **Expected:** This ADR fixes the cross-kind rules before any kind is implemented. No caller path or option. Paths the planner must pass (mountpoint, fstab marker) come from a closed checker: absolute, no newline, not a device path the caller typed. Stdin is empty unless a kind names a planner-built script and that script is part of the digest. A leading dash is refused. Operands go after `--` where the tool allows it. The force-flag ban stays. Each kind's own flags stay in its amendment.
- **Observed:** The force-flag ban, `SecureToolPath`, the fixed environment, the output cap, and the kernel-name ban are present. Path, stdin, and leading-dash rules are absent, and section 2's "no path" rule conflicts with kinds that need a path.

## C-3-4. Helper sandbox

- **Severity:** High for the denylist conflict and for policy living only in the planner. Medium for the extra writable paths. Both are confirmed and recorded as one finding so the unit is read together.
- **Status:** Confirmed. One note under Uncertainties is speculative and is not part of this finding.
- **Section:** ADR 0019 sections 1 and 5, and Consequences.
- **Evidence:**
  - Replace unit today: `DeviceAllow=block-device-mapper r` (line 31); `SystemCallFilter=~@mount ...` (line 57); `ReadWritePaths=-/etc/zfs` only (line 39); `ProtectSystem=full` (line 38); `NoNewPrivileges=yes` (line 35); `PrivateTmp=yes` (line 40); `PrivateNetwork=yes` (line 41); `InaccessiblePaths` includes `/etc/homelab-control` (line 59).
  - Section 1 changes device-mapper to read-write, leaves `@mount` allowed, and sets `ReadWritePaths` to all of `/etc/fstab`, `/etc/lvm/archive`, `/etc/lvm/backup`, `/etc/zfs`, `/etc/mdadm`, and `/run`. It also allows read-write on `block-sd`, `block-blkext`, `block-virtblk`, `block-md`, `/dev/zfs`, and `/dev/mapper/control`, with ambient `CAP_SYS_ADMIN` and `CAP_SYS_RAWIO`. `PrivateDevices=no` matches the replace unit.
  - Section 5's `# homelab-control:<id>` marker is a planner rule. `ReadWritePaths` still grants the whole files and directories. The sandbox cannot see a marker.
  - Section 1 does not restate `ProtectSystem=full`, `NoNewPrivileges=yes`, `PrivateTmp=yes`, `KillMode=process`, or the memory and task caps. "Reuses the sandbox" is the only instruction to keep them.
  - Consequences accept wider device access than replace. The unit does not encode the protected-device policy. A planner check that is skipped, or that follows the section 4 exception too broadly, runs as root with those devices writable.
- **Expected:** The unit copies the replace denials that section 1 does not intentionally widen, in the unit text, not only by the word "reuses". Writable paths are the smallest set that the tools need, and `/run` is a private subdirectory. Marker ownership is not the only control on `fstab`. The protected-device rule has a second check the sandbox or a mandatory pre-exec refusal actually enforces. The denylist file is readable, and unreadable means refuse (C-3-2).
- **Observed:** The written deltas widen device-mapper, `@mount`, and several host config paths including all of `/run`. The marker rule is not enforced by the sandbox. The denylist directory is inaccessible if the replace `InaccessiblePaths` line is copied. The protected-device policy is planner text plus an empty file.

## C-3-5. Lock persistence

- **Severity:** High.
- **Status:** Confirmed.
- **Section:** ADR 0019 sections 6 and 7.
- **Evidence:**
  - Section 6: each apply locks every device identity and every stack, stores that in the journal intent, and an intent with no outcome keeps those locks after restart until an administrator reviews it. Concurrent replacement and expansion of one stack are refused.
  - `Framework.Lock` sets `f.locks[domain]` in process memory and returns a release function (`backend/internal/broker/writes/writes.go` lines 255–271). A restart drops the map. `Recover` does not rebuild it.
  - `Record.Target` is one string (`writes.go` line 294), not a set of identities and stack names.
  - `Framework.Read` scans at most the newest `32 << 20` bytes (`writes.go` lines 340–357). An older intent with no outcome is invisible, so its lock cannot be restored from that read.
  - `Recover` writes `op.interrupted` and states that nothing is retried (`writes.go` lines 401–419). It does not leave a lock held.
  - Section 6 does not define the lock record, who may clear it, or what "administrator reviews it" writes.
  - Section 7: `mdadm --grow`, `lvconvert`, a background `btrfs balance`, `zpool scrub`, and `smartctl -t` report success when the tool returns. The helper does not keep the request open. A success outcome is the condition section 6 uses to stop holding the lock, while the kernel work can still be running.
- **Expected:** Every unrecovered intent still holds a lock per strongest device identity and per stack until a typed review clears it. Startup reads the whole journal, not only the last 32 MiB. The lock covers kernel work that continues after the tool returns. The record can store more than one target.
- **Observed:** The ADR says the locks persist. The journal code it builds on keeps locks in memory, stores one target string, and forgets intents outside a 32 MiB tail. Long operations are finished, for locking purposes, when the userspace tool exits.

## C-3-6. Partial-failure recovery

- **Severity:** High.
- **Status:** Confirmed.
- **Section:** ADR 0019 sections 2 and 6.
- **Evidence:**
  - Section 2 stops at the first non-zero exit, timeout, or error, then read-back. A command that ran and is not confirmed is `uncertain` and is not retried. The sentence is about that request's observed command. It does not list the commands that already succeeded, and it does not say the following commands stay unrun after a restart.
  - Section 6 records one intent for the apply. `Intent` runs before execute (`writes.go` lines 322–327) and stores one `Record`. There is no per-command record before each exec.
  - `Recover` does not retry (`writes.go` lines 401–419). Section 6 does not require the helper to use that path, and it does not say startup must not execute the remaining commands. "Never retried" in section 2 is only the uncertain command.
  - No sentence requires undoing commands that already succeeded, and no sentence forbids an automatic undo. Leaving the prefix in place is the safe default only if the prefix is recorded.
- **Expected:** Each command is journaled before it runs. On a failure, the report names the committed prefix, the uncertain command, and the commands that did not run. Startup records the operation interrupted and executes nothing. Earlier successful commands stay applied. There is no automatic undo in this ADR.
- **Observed:** One intent covers the whole apply. Stop-on-first-failure and "uncertain, never retried" cover the command that was watched. The committed prefix and the restart behavior are unspecified.

## Uncertainties (not findings)

- **NVMe device class.** Section 1 does not name `block-nvme`. If the replace pattern is followed literally, an omitted `DeviceAllow` fails closed for NVMe. That is not a hole. Do not add a device class that this review did not measure on hardware.
- **Volatile digest fields.** If "device evidence" includes clocks, temperatures, or reordered tool text, reviews will fail closed with a mismatch. That is availability, not a bypass. C-3-1 asks for a named stable digest instead.
- **AppArmor.** Section 1 requires a profile like `hc-storage-replace`, plus the tool list. No AppArmor profile for that helper was found under `packaging/` in this tree. This review did not compare a profile body.
- **Inherited unit lines.** If the implementer copies the whole replace unit and then applies only the listed deltas, `ProtectSystem`, `NoNewPrivileges`, and `PrivateTmp` carry over. The ADR text does not require that copy in the unit itself. C-3-4 stands either way for the widenings and the denylist path.

## Commands run

Read-only inspection of the worktree at `6b080baf539893fb1a68ea19562a50dd769f6093`:

- `git rev-parse HEAD`, `git status`, `git log -1`, `git config` (user.name and user.email are unset; they were not set).
- Read `docs/adr/0019-storage-write-helper.md`, `docs/m2/OWNER-DECISIONS.md` (storage section), `docs/storage/COUNCIL.md`, `docs/storage/council/README.md`.
- Read `backend/internal/storagecap/op.go`, `backend/internal/storagecap/claim.go`, `backend/internal/broker/writes/writes.go` (lock, journal, recover), `backend/cmd/hc-storage-replace/inspect.go` and the serial check in `main.go`, and `packaging/common/homelab-control-storage-replace@.service`.

No `go test`. No package install. No disk or pool command.

## What remains true after this file

ADR 0019 stays **Proposed**. Implementation and disposable-VM testing stay inside the owner line already recorded on 2026-12-21. Production activation and a stable release stay owner decisions. This file is not a grade.
