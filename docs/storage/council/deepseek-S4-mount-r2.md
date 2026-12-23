# DeepSeek read-only check: S4 mount r2

- **Agent:** ANALYST / DeepSeek (task S4-mount-r2)
- **Checked commit:** `da9531a9eb9b90fe4313665012b7a299ae806faa` on `origin/feat/storage-s4-mount`
  (PR 240), parent `db4d8ce13fefb33b8b459e2ed392e9da2f5b5d90` (merge of `8afb8f8` and the pin commit
  `ea21950`). Not on main (`aac08377`) or the LVM/mkfs tips. The pin claims at `ea21950` were already
  checked and are not re-read here.
- **Verdict:** all seven claims are **present**. Findings are from reading the code and running the
  tests, not from the commit message. The "Independent review of the mount kinds, round 2 (Codex)"
  note is a review response, not a grade of `da9531a`.

## Claim 1 — a refusal before `systemctl start` only restores the table and removes the directory; `stop` runs only after a start was attempted: present

`backend/internal/storageapply/planmount.go`:

- `undo` (around `:226-244`) restores the table via `host.RestoreFstab`, runs `daemon-reload`, and
  removes the directory it made — it never calls `systemctl stop`.
- `rollback` (`:250-263`) calls `systemctl stop` first, then `undo`; it is only reached after
  `systemctl start` was attempted (`:296`) or a wrong mount was found after start.
- The pre-start refusals all route to `undo` (no stop): `daemon-reload` failure, a changed mount
  point (`:284-285`), a moved UUID link (`:287-288`), and a duplicate UUID (`:292-293`). A
  `WriteFstab` failure only removes the directory.

Tests `TestMountPreStartRefusalNeverStops`, `TestMountReloadFailureNeverStops`, and
`TestMountReportsAMountPointLeftBehind`.

## Claim 2 — a start or stop past its timeout is uncertain, never failed: present

`backend/internal/storageapply/planmount.go`:

- `systemctl` returns `ctlResult{timeout: true}` when `Host.Run` fails with `ErrTimeout`
  (`:156-173`).
- start: `rollback("systemctl start "+..., r.timeout)` (`:296`); `rollback` returns
  `OutcomeUncertain` whenever `uncertain` is set (`:259-263`), so a timed-out start is never
  `Failed` even after everything is undone.
- stop (unmount): `case mounted && r.timeout: return finish(OutcomeUncertain, ...)` (`:339-340`);
  only a confirmed-still-mounted non-timeout stop is `Failed`.

Test: "start times out" expects `OutcomeUncertain` (planmount_test.go).

## Claim 3 — review and the pre-start check scan every block device for the UUID; the scan fails closed: present

`backend/internal/storageapply/planmount.go`:

- review: `if err := uniqueUUID(host, uuid, fact.Rdev); err != nil { return plan{}, err }` (`:140`).
- pre-start: `if err := uniqueUUID(host, m.uuid, m.rdev); err != nil { return undo(...) }` (`:292`).
- `uniqueUUID` (`:317-...`) calls `host.UUIDHolders(uuid)` and refuses any holder `!= rdev`.

`backend/internal/storageapply/mountfs.go` `:341-...` `UUIDHolders` reads every entry of
`/sys/class/block` (partitions, md, dm, loop), checks udev's record and the device's own superblock,
skips size 0, and fails closed (`cannot(name)` at `:357/:364/:369/:381`) on any unreadable size/dev,
udev error, or superblock read it cannot rule out.

Tests `TestUUIDHoldersFailsClosed` and `TestMountRefusesADuplicateUUID`.

## Claim 4 — the unmount digest binds mount ID, root, type and options; a bind mount is refused: present

`backend/internal/storageapply/mountfs.go`:

- `MountedAt` `:266` builds `MountState{ID: f[0], Rdev: f[2], Root: unescapeFstab(f[3]), ..., ReadOnly:
  ...}`.

`backend/internal/storageapply/planmount.go`:

- `:87-88` the reviewed mount's digest binds `state.ID, state.Rdev, state.Root, state.FSType,
  strconv.FormatBool(state.ReadOnly)` (the read-only option).
- `:81` the already-mounted review refuses when `state.Root != "/"` (a bind mount of part of the
  filesystem): "the filesystem mounted at ... is not the one its /etc/fstab line names".

Test `TestUnmountBindsTheReviewedMount` (a re-mounted same-disk mount with a new ID is refused, and a
`Root: "/sub"` bind mount is refused).

## Claim 5 — safefile: 10 s lock deadline, compare again before the rename, restore without overwriting the backup, mergerfs reports: present

`backend/internal/safefile/replace.go`:

- `:29` `LockTimeout = 10 * time.Second`; `lockDir` (`:33-38`) waits at most `LockTimeout` and
  returns `ErrBusy` (`:22`) past it.
- `:140` `Replace` passes `matches(path, expected, max)` to `writeUnique`, which runs `beforeCheck()`
  and the check just before `os.Rename` (`:175-177`) — a second content compare immediately before
  the rename.
- The residual is named in the `Replace` doc comment: a program that edits fstab without the lock
  can still change it between that compare and the rename (one `rename` system call).

`backend/internal/storageapply/mountfs.go` `RestoreFstab` calls `replaceFstab(expected, text, "")`
(empty backup), so a rollback keeps the backup the forward change made instead of overwriting it.
`backend/cmd/hc-mergerfs-apply/main.go` `persist` undoes the fstab change and, when that undo fails,
returns "then /etc/fstab could not be restored (...) so its new line may remain".

Tests `TestReplaceGivesUpOnAHeldLock`, `TestReplaceComparesAgainBeforeTheRename`, `TestRemoveIsConditional`,
`TestPersistRollbackKeepsAnotherWritersLine`.

## Claim 6 — MakeDir returns the directory identity; RemoveDir is conditional; a created-but-unset-up directory is removed or uncertain: present

`backend/internal/storageapply/mountfs.go`:

- `:200` `MakeDir` returns the directory identity (`dirID` = device:inode), and returns `errDirLeft`
  (`:69`) when it created the directory but could not finish the set-up and could not remove it again.
- `:238-247` `RemoveDir(path, id)` removes only while the path is still that directory (no symlink,
  is a directory, same device:inode), otherwise it errors "is no longer the directory the helper made".

`planmount.go` `applyMount` turns `errDirLeft` into `OutcomeUncertain` ("created but could not be set
up, and could not be removed again; /etc/fstab was not changed").

Tests `TestMakeAndRemoveDir`, `TestMakeDirUndoesAFailedSetUp`.

## Claim 7 — each mount or unmount step is written to the journal before it runs (C-3-6): present

`backend/internal/storageapply/plan.go` `:25` `var StepLog = func(string) {}`.
`backend/cmd/hc-storage-apply/main.go` binds `storageapply.StepLog` to stderr ("hc-storage-apply:
running: ...", ADR 0019 C-3-6). `systemctl` logs the argv before `Host.Run`; `applyMount` logs
`mkdir`, `rmdir`, `restore /etc/fstab`, and each `write /etc/fstab` before the operation runs.

Test `TestMountJournalsEachStep`.

## Evidence

Ran (non-root, `GOPROXY=off`, `umask 0022`, fixtures only, no host disk):

```
cd backend && umask 0022 && GOPROXY=off go test -count=1 ./internal/storageapply/ ./internal/safefile/ ./internal/broker/ops/ ./cmd/hc-mergerfs-apply/ ./cmd/hc-storage-apply/
```

Result: all five packages `ok`. Claim-specific tests pass, including
`TestMountPreStartRefusalNeverStops`, `TestMountReloadFailureNeverStops`, `TestUUIDHoldersFailsClosed`,
`TestUnmountBindsTheReviewedMount`, `TestReplaceGivesUpOnAHeldLock`, `TestReplaceComparesAgainBeforeTheRename`,
`TestMakeDirUndoesAFailedSetUp`, and `TestMountJournalsEachStep`.

Read-only; only this new file is written. `COUNCIL.md` and product code are untouched.
