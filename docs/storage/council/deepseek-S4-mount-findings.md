# DeepSeek read-only check: S4 mount findings

- **Agent:** ANALYST / DeepSeek (task S4-mount-findings)
- **Checked commit:** `ed47e8465ef519ba9ee54e8826d84ca7641efdc1` on `origin/feat/storage-s4-mkfs`
  (PR 242). New code under review is `8afb8f81609ef5d674a6c56e5b95e85f072218b2` on
  `origin/feat/storage-s4-mount` (PR 240), parent `19210459`; merged into the multi-tool tip via
  `7c58564`. `safefile/replace.go` matches `8afb8f8`; `mountfs.go`, `planmount.go`,
  `planmount_test.go` and `storagemount_test.go` differ because the XFS/Btrfs merge touched them.
- **Verdict:** all nine claims are **closed** (present). Two claims are *generalized* rather than
  missing: the hard-coded `ext4` filesystem-type checks in claims 4 and 7 became the reviewed
  filesystem type because XFS/Btrfs mounts were merged in. Findings are from reading the code and
  running the tests, not from the commit message.

## Claim 1 — the UUID leads to the reviewed device; cloned fs refused; identity re-checked; wrong mount stays uncertain: closed

`backend/internal/storageapply/planmount.go`:

- Review (`:134-135`): `if r, ok := host.SpecRdev("UUID=" + uuid); !ok || r != fact.Rdev` → refuse
  "the filesystem UUID ... does not lead to this disk (another disk may hold a copy ...)".
- Just before `systemctl start` (`:247-248`): the same check against `m.rdev` → rollback "the
  filesystem UUID no longer leads to the reviewed disk".
- After the mount (`:261-265`): `host.Inspect(m.byID)` must still give `fact.Rdev == m.rdev` and
  `fact.Identities` containing `m.key`, with no `Shared`; otherwise rollback with `wrong=true`.
- A wrong mount is uncertain even when the rollback is clean: `:258-260` pass `wrong=true` for a
  wrong device or wrong type/read-only, and `rollback` returns `OutcomeUncertain` whenever
  `len(left) > 0 || wrong` (`:219-221`).

## Claim 2 — every directory above the mount point is root-owned and unwritable by others; the new directory's mode is set through its descriptor: closed

`backend/internal/storageapply/mountfs.go`:

- `:100-103` `trustedDir` refuses `st.Uid != trustedOwner` (0) or `mode & 0o022 != 0`.
- `:131` applied to every existing directory on the way up except the leaf (`i != len(parts)-1`).
- `MakeDir` `:175`/`:180` opens the just-created directory `O_RDONLY|O_DIRECTORY|O_NOFOLLOW` and
  calls `f.Chmod(0o755)`, never a path `Chmod` that could be swapped.

## Claim 3 — /etc/fstab replaced only if it still holds the planned content, under a shared flock; rollback restores only the helper's own version: closed

`safefile/replace.go` (identical to `8afb8f8`):

- `Replace` opens `filepath.Dir(path)` and takes `syscall.Flock(LOCK_EX)` on that directory fd, so
  every Homelab Control writer of `/etc/fstab` serializes on `/etc`.
- It compares the current content to `expected` and returns `ErrChanged` on any mismatch (nothing
  written); `mountfs.go` `WriteFstab` maps that to `errFstabChanged`.
- `hc-mergerfs-apply/main.go` now also calls `safefile.Replace(fstab, backup, old, merged, ...)`,
  so both helpers share the lock.
- Rollback (`planmount.go`) calls `host.WriteFstab(m.after, m.before)`, i.e. it only replaces the
  table if it still holds the helper's own `after` content; a concurrent edit is refused.

## Claim 4 — unmount verifies the mounted filesystem is the one its line names; stacked mounts refused; mount state in the digest: closed (one check generalized)

- `planmount.go:81` at review: `if r, ok := host.SpecRdev(f[0]); !ok || r != state.Rdev ||
  state.FSType != f[2]` → refuse "the filesystem mounted at ... is not the one its /etc/fstab line
  names". (Generalized: at `8afb8f8` the type check was `!= "ext4"`; here it is the fs type named by
  the fstab line.)
- `mountfs.go:219` `MountedAt` refuses with `CodePolicy` when `len(found) > 1` ("more than one
  filesystem is mounted at" path).
- `planmount.go:85` the unmount digest includes `strconv.FormatBool(mounted)` and `state.Rdev`.

## Claim 5 — the table keeps its mode and owner; the backup is 0600: closed

`safefile/replace.go` reads the existing file's `mode`, `uid`, `gid` (`Lstat` + `Stat_t`) and
`writeUnique` applies `f.Chmod(mode)` and `f.Chown(uid, gid)` before the rename; the backup is
written with `writeUnique(backup, current, 0o600, -1, -1)`.

## Claim 6 — systemctl errors reconciled against mountinfo; every rollback step checked; failed only when nothing changed: closed

`planmount.go`:

- `applyUnmount` (`:273-288`) after a `systemctl stop` failure re-reads `MountedAt`: still mounted →
  `OutcomeFailed` (nothing changed); unmounted → `OutcomeUncertain`; unreadable → `OutcomeUncertain`.
- `rollback` (`:199-226`) checks `systemctl stop`, `MountedAt`, `WriteFstab` (including
  `errFstabChanged`), `daemon-reload`, and `RemoveDir`, collecting any failure into `left` →
  `OutcomeUncertain`. It returns `OutcomeFailed` only when `len(left) == 0 && !wrong` (i.e. every
  step succeeded and nothing was left mounted/changed).

## Claim 7 — the read-back checks the filesystem type and the read-only flag: closed (generalized from ext4)

`planmount.go:259` `case state.FSType != m.fs || state.ReadOnly != m.readOnly:`. At `8afb8f8` this
was `state.FSType != "ext4"`; at this tip it is the reviewed filesystem type `m.fs` (ext4, xfs or
btrfs), so the ext4 case is still covered. The read-only flag check is unchanged.

## Claim 8 — only end-of-file proves a mount point empty: closed

`mountfs.go:147-152`: `readDirNames(dir, 1)`; `len(names) > 0` → not empty; `!errors.Is(err,
io.EOF)` → `unreadable("mount point "+path)` with the comment "Only EOF proves the directory
empty; a read error does not."

## Claim 9 — the guard requires ReadWritePaths=/etc /mnt /srv: closed

`packaging/common/homelab-control-storage-apply@.service:53` contains
`ReadWritePaths=/etc /mnt /srv` (the LVM merge also added the `/run/lvm ...` line at `:56`);
`guard_test.go` `TestStorageApplyHelperConfined` asserts the `/etc /mnt /srv` line and rejects any
other writable path.

## Evidence

Ran (non-root, `GOPROXY=off`, `umask 0022`, fixtures only, no host disk):

```
cd backend && umask 0022 && GOPROXY=off go test -count=1 ./internal/storageapply/ ./internal/safefile/ ./internal/guard/ ./cmd/hc-mergerfs-apply/ ./internal/broker/ops/
```

Result: all five packages `ok`. Note: under the environment's default `umask 0077`, one
pre-existing, unrelated test in `internal/broker/ops` (`TestDockerOnboardingPlanApplyCreatesAndRevalidates`)
fails because it creates `0o755` directories; with `umask 0022` it passes. It is not touched by this
commit and is not a regression.

Read-only; only this new file is written. `COUNCIL.md` and product code are untouched.
