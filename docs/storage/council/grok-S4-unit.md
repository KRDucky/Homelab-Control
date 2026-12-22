# S4 helper unit at c8a5e1d

- **Reviewer:** SENTINEL. Read-only. This is not a grade and not an approval.
- **Code:** `origin/feat/storage-s3-lvm` at `c8a5e1d4c40e96a71c94a873c31911fc188682b9`. That tip includes `feat/storage-s4-mount` at `7e5361b09b79488322e0e62c6f375a07f0d0d18e`, which includes the pin tip `98018c0ec2ab63ce0795e2b3c23bcb306c03f516`. Pull request #241 is open, stacked on #240, stacked on #239. Author KRDucky. The commits name Claude Opus 5.5 as co-author.
- **Compared:** `packaging/common/homelab-control-storage-apply@.service` and the guard lines that pin it, from `98018c0` to `c8a5e1d`. Three commits touch those files: `55e7cdc`, `7e1aaeb`, and `c3aac85`. The LVM grammar and the Storage page were not reviewed.
- **ADR 0019:** status line is still **Proposed**. This note does not accept it.

## Result

| Claim | At c8a5e1d |
| --- | --- |
| `ExecStartPre=-+/usr/sbin/modprobe -q -a dm-raid dm-cache dm-cache-smq` runs outside the sandbox, as root, and names only those three modules | Partial |
| `DeviceAllow` lets the service write device-mapper devices, including `/dev/mapper/control` | Closed |
| `ReadWritePaths` lets the service write `/etc`, `/mnt`, and `/srv` | Closed |
| The capability set is still `CAP_SYS_ADMIN CAP_SYS_PTRACE CAP_DAC_READ_SEARCH`, and the fd-link comment still does not match the unit | Closed |
| The syscall filter still denies `@mount` | Closed |

## Partial: the modprobe line

Line 15 is exactly `ExecStartPre=-+/usr/sbin/modprobe -q -a dm-raid dm-cache dm-cache-smq`. The arguments name `dm-raid`, `dm-cache`, and `dm-cache-smq`. No other `ExecStart` line exists. `TestStorageApplyHelperConfined` allows that line and `ExecStart=/usr/lib/homelab-control/hc-storage-apply`, and rejects any other line that starts with `ExecStart` (`guard_test.go` lines 941–943).

On this host, `systemd.service` says the `-` prefix records a failing exit and treats it as success, and the `+` prefix runs the process with full privileges. `User=`, `Group=`, `CapabilityBoundingSet=`, and the filesystem namespace options are not applied to that one command. `systemd.exec` says a command prefixed with `+` is not subject to the syscall filter. The unit sets `User=root` and `Group=root` (lines 26–27). A system service whose user line is skipped still starts as root. That part of the claim matches the file.

`systemd.resource-control` on this host says `DeviceAllow=`, `DevicePolicy=`, and `IPAddressDeny=` apply to the whole control group and cannot be bypassed by `+`. This unit sets `DevicePolicy=closed` and `IPAddressDeny=any`. The modprobe command is outside the process sandbox. It is still inside those cgroup limits. That is why the "outside the sandbox" sentence is partial.

The unit comment (lines 11–14) calls this a fixed command outside the sandbox. The guard pins the text. This note did not run `modprobe` and did not measure which extra modules that command would pull in as dependencies.

## Closed: device-mapper write

`DevicePolicy=closed` remains. `DeviceAllow=block-device-mapper` changed from `r` to `rw` (line 37). Line 38 adds `DeviceAllow=/dev/mapper/control rw`. The guard allow map requires both lines and rejects any other `DeviceAllow=` (`guard_test.go` lines 924–930). The same map still allows `block-sd`, `block-blkext`, and `block-virtblk` read-write, as before.

Lines 28–30 still say device-mapper stays read-only. That comment does not match the new `DeviceAllow` lines. The access lines themselves do grant write.

## Closed: `/etc`, `/mnt`, and `/srv`

`ProtectSystem=strict` remains (line 48). Line 53 is `ReadWritePaths=/etc /mnt /srv`. With `ProtectSystem=strict`, those paths are the ones this line opens for writing. The guard requires that exact line and rejects any other `ReadWritePaths=` that is not the second line below (`guard_test.go` lines 926–934).

A second line also grants write, with the path prefix `-` so a missing path is ignored: `-/run/lvm`, `-/run/lock/lvm`, `-/run/dmeventd-server`, and `-/run/dmeventd-client` (line 56). `InaccessiblePaths` still hides `/etc/homelab-control` (line 81). The `/etc` grant is the rest of `/etc`, including the fstab path the comment names.

## Closed: the capability set and the fd-link comment

Lines 45–46 are still:

`CapabilityBoundingSet=CAP_SYS_ADMIN CAP_SYS_PTRACE CAP_DAC_READ_SEARCH`

`AmbientCapabilities=CAP_SYS_ADMIN CAP_SYS_PTRACE CAP_DAC_READ_SEARCH`

The guard still requires both strings (lines 913–914). The comment above them (lines 40–44), and the guard comment at lines 911–912, still say `CAP_SYS_PTRACE` and `CAP_DAC_READ_SEARCH` only read other processes' fd links. Both settings apply to the whole helper. Nothing in the unit drops them after the fd scan. The same comment therefore still does not match the unit. `64a36d4` already recorded that the capability is wider than listing `/proc/<pid>/fd`.

The `+` modprobe command is the exception: `CapabilityBoundingSet=` is not applied to a command prefixed with `+`. The two capability lines of the helper are unchanged.

## Closed: `@mount` stays denied

Line 79 is still `SystemCallFilter=~@mount @swap @reboot @module @obsolete @debug @cpu-emulation @clock`, after `SystemCallFilter=@system-service` (line 78). The diff from `98018c0` does not change those lines. The guard still requires the deny line (line 915). The unit comment (lines 49–52) says `@mount` stays denied because PID 1 does the mount through `systemctl`. That sentence is the comment. This note did not watch a mount.

The same `+` exception applies: the modprobe command is not subject to this filter. The filter on the helper still denies `@mount`.

## Pull request story, not checked

Pull request #241 and commit `c3aac85` say that on Debian 13 and Ubuntu 26.04 `lvcreate --type raid6` failed inside the sandbox because the modules were not loaded, and that a later disposable-VM run with the modules loaded passed 39 of 39 checks and 7 of 7 checks after reboot on each guest. This note did not re-run a VM, did not read that diagnosis file, and does not use those counts as evidence. The five claims above are what the unit file and the guard test show.

## Not checked

No host disk and no tank pool. `modprobe`, `mount`, and `lvcreate` were not run. Graphify was not installed. The LVM grammar and the Storage page were not reviewed. This is not a grade. ADR 0019 stays Proposed.

## Commands

`git diff 98018c0 c8a5e1d` for the helper unit and `guard_test.go`. `git show` of the unit at `c8a5e1d`. `man systemd.service`, `man systemd.exec`, and `man systemd.resource-control` for the `+` prefix and for which cgroup settings it does not skip. `gh pr view 241` for the test-machine story, kept separate above. `go test -count=1 -run TestStorageApplyHelperConfined ./internal/guard/` from a detached checkout of `c8a5e1d` reported `ok` in 0.017s. That checkout was removed. The docs worktree was created from `64a36d468d1fb70ca3f35c633bf67836712ab42e`. The storage-C-3 worktree was not used.
