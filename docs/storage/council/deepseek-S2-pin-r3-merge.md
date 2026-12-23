# DeepSeek read-only check: S2 pin r3 merge-forward

- **Agent:** ANALYST / DeepSeek (task S2-pin-r3-merge)
- **Checked commit:** `91ef81ed1fa668c2a46a9cd6b4f0e203fe7b48a3` on `origin/feat/storage-s4-mkfs` (PR 242)
- **Merge chain:** `2dfd995` → `f1b21331` (PR 240) → `9654a9b9` (PR 241) → `91ef81ed` (PR 242)
- **Verdict:** all three claims are **closed** (present as described), and `planlvm.go` still uses the
  two distinct sentences. Findings are from reading the code and running the tests, not from the
  commit messages. `plan.go` and `run.go` differ from `2dfd995` here because this tip also has
  mounts, XFS, Btrfs and RAID.

## Claim 1 — Apply re-reviews under the pin and refuses on a mismatch: closed

`backend/internal/storageapply/plan.go`:

- `:260` `defer dev.Close()` keeps the pinned file open through the rest of `Apply`.
- `:265-266` `if again, err := review(host, req); err != nil || again.digest != p.digest { return
  refused(refuse(CodeConflict, "the disk changed while it was being pinned; nothing was written")) }`

The fresh review runs while the device is held open, and any identity/uniqueness/extent/geometry
change (or a failed review) produces `CodeConflict` before `host.Run`, writing nothing. The wording
is exactly "the disk changed while it was being pinned; nothing was written".

Test `TestApplyRefusesADiskReplacedBeforeThePin` (`storageapply_test.go:843`) still passes here
(other identity / shared / other extent, each for GPT and mkfs).

## Claim 2 — the child still gets the pinned file as its only extra file: closed

`backend/cmd/hc-storage-apply/run.go` now routes device decisions through `childArgs` and `command`:

- `:49-51` `pinnedDevice = "/dev/fd/3"`.
- `:110-120` `childArgs` replaces the device path with `pinnedDevice` only for a command that uses a
  device (`storageapply.UsesDevice`), refuses a device-using command with no pinned file, and refuses
  a non-device command that was given one.
- `:125-130` `command` sets `cmd.ExtraFiles = []*os.File{dev}` only when `dev != nil`, a fixed
  `cmd.Env` (`PATH=/usr/sbin:/usr/bin:/sbin:/bin`, `LC_ALL=C`), and the given stdin. So the pinned
  file is the child's fd 3 and the only file it inherits.

Commands the tests at this tip cover:
- `TestCommandWritesThePinnedDevice` (`main_test.go:112`) checks the three device-using argv shapes
  through `childArgs` + `command`: `mkfs.ext4 -q -- <byID>` (ext4 write),
  `sfdisk --wipe=always --wipe-partitions=always -- <byID>` (GPT write), and
  `sfdisk --json -- <byID>` (GPT read-back); each asserts `ExtraFiles == [dev]`, the fixed env, and
  no `by-id` in the args.
- `TestRunRefusesBeforeExec` (`main_test.go:92-94`) additionally asserts `systemctl daemon-reload`
  (a non-device command) refuses a device.
- `TestApplyRunsOnThePinnedDevice` (`storageapply_test.go:871`) confirms the write and the GPT
  read-back each receive the exact pinned file (`h.Devs[0]`), still open (`OpenAtRun` true).

## Claim 3 — the scan reads in batches of 256 and refuses past a limit: closed

`backend/internal/storageapply/pin.go`:

- `:191-205` `readDirBounded` loops `f.ReadDir(256)` and, after each batch, `if len(out) > limit {
  return nil, errTooMany }`, so a directory that passes the limit is refused while it is read.
- `:122` `readDirBounded(proc, maxScanProcs+256)` and `:139` `readDirBounded(dir, maxScanFDs-fds)`
  bound the `/proc` listing and each per-process fd directory; `:124`/`:141` map `errTooMany` to the
  `too many processes` / `too many open files` refusals.

Test `TestReadDirBoundedRefusesPastTheLimit` (`pin_test.go:248`) passes here.

## planlvm.go still has two sentences: yes

`backend/internal/storageapply/planlvm.go`, `stillOurs`:

- `:452-453` `if !slices.Contains(after.Identities, d.key) { ... "no longer reports the reviewed
  identity as its own" }` (missing identity).
- `:455-456` `if _, shared := after.Shared[d.key]; shared { ... "another disk also reports the
  reviewed identity of %s, so the result cannot be tied to one disk" }` (shared identity).

`planlvm_test.go:451-454` still maps `"identity gone"` → `"no longer reports the reviewed identity"`
and `"now shared"` → `"another disk also reports the reviewed identity"`. Both sentences are intact
in this merged tip.

## Not fixed here (not treated as defects)

- The brief moment before the command starts is the accepted residual.
- The unit capabilities inherited by sfdisk/mkfs are not changed here.

## Evidence

Ran (non-root, `GOPROXY=off`, fixtures and `FakeHost` only, no host disk):

```
cd backend && GOPROXY=off go test -count=1 ./internal/storageapply/ ./cmd/hc-storage-apply/
```

Result: both packages `ok`; the four regression tests above run and pass individually under `-run`.

Read-only; only this new file is written. `COUNCIL.md` and product code are untouched.
