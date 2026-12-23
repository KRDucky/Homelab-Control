# DeepSeek read-only check: S2 pin round 3

- **Agent:** ANALYST / DeepSeek (task S2-pin-r3)
- **Checked commit:** `2dfd9952477712a1b7d43852064a94b76a8ca313` on `origin/feat/storage-c31-pin` (PR 239)
- **Parent:** `0748c4c3de82109ad73fcd12cee9fdb4627d76e9`
- **Verdict:** all three claims are **closed** (present as described). Findings are from reading the
  code and running the tests, not from the commit message.

## Claim 1 — Apply re-reviews under the pin and refuses on a digest mismatch: closed

`backend/internal/storageapply/plan.go`:

- `:217` `defer dev.Close()` keeps the pinned file open through the rest of `Apply`.
- `:222-223` `if again, err := review(host, req); err != nil || again.digest != p.digest { return
  refused(refuse(CodeConflict, "the disk changed while it was being pinned; nothing was written")) }`

The fresh `review` runs while the device is held open (its number cannot pass to another disk while
it is open), so a change in identity, uniqueness, extent or geometry changes the digest (or fails
review) and the refusal fires before `host.Run`, writing nothing. The refusal wording is exactly
"the disk changed while it was being pinned; nothing was written".

Test `TestApplyRefusesADiskReplacedBeforeThePin` returns `CodeConflict`, zero runs, one pin, the
"nothing was written" text, and a closed pinned device, for `other identity`, `identity shared` and
`other extent`, each on both `gptReq()` and `mkfsReq()`.

## Claim 2 — the child gets the pinned file as its only extra file: closed

`backend/cmd/hc-storage-apply/run.go`:

- `:88-92` `command()` builds `args := append(slices.Clone(argv[1:len(argv)-1]), pinnedDevice)`
  with `pinnedDevice = "/dev/fd/3"` (`:47`), `cmd.ExtraFiles = []*os.File{dev}` (the pinned file,
  the only extra), and a fixed `cmd.Env` (`PATH=/usr/sbin:/usr/bin:/sbin:/bin`, `LC_ALL=C`).

Commands covered by the tests:
- `backend/cmd/hc-storage-apply/main_test.go` `TestCommandWritesThePinnedDevice` checks all three
  argv shapes the helper runs: `mkfs.ext4 -q -- <by-id>` (ext4 write),
  `sfdisk --wipe=always --wipe-partitions=always -- <by-id>` (GPT write), and
  `sfdisk --json -- <by-id>` (GPT read-back). Each asserts the by-id path is replaced by
  `/dev/fd/3`, `ExtraFiles == [dev]`, the fixed env, and no `by-id` in any arg.
- `backend/internal/storageapply/storageapply_test.go` `TestApplyRunsOnThePinnedDevice` asserts the
  write and, for GPT, the read-back both receive the exact pinned file (`h.Devs[0]`) and that it is
  still open at each run (`OpenAtRun` true; one run for mkfs, two for GPT).

So both the write and the partition-table read-back receive that still-open file.

## Claim 3 — the open-file scan reads in batches of 256 and refuses past a limit: closed

`backend/internal/storageapply/pin.go`:

- `:191-205` `readDirBounded` opens the directory and loops `f.ReadDir(256)`; after each batch it
  does `if len(out) > limit { return nil, errTooMany }`, so a directory that passes the limit is
  refused while it is read, not after it is fully held in memory and sorted.
- `:122` `readDirBounded(proc, maxScanProcs+256)` bounds the `/proc` listing, and `:139`
  `readDirBounded(dir, maxScanFDs-fds)` bounds each per-process fd directory; `:124` and `:141`
  map `errTooMany` to the existing `too many processes` / `too many open files` refusals.

Test `TestReadDirBoundedRefusesPastTheLimit` reads a 600-entry directory at exactly the limit
(600, no error) and past it (599, `errTooMany`), and lowers `maxScanFDs` to verify the pin refuses
with `too many open files`.

## Not fixed here (not treated as defects)

- The brief moment before the command starts (a program opening the disk after the scan) is the
  accepted residual.
- The unit capabilities inherited by sfdisk/mkfs are not changed here; that is a confinement change
  with VM evidence, out of this commit's scope.

## Evidence

Ran (non-root, `GOPROXY=off`, fixtures and `FakeHost` only, no host disk):

```
cd backend && GOPROXY=off go test -count=1 ./internal/storageapply/ ./cmd/hc-storage-apply/
```

Result: both packages `ok`; the four regression tests above run and pass individually under `-run`.

Read-only; only this new file is written. `COUNCIL.md` and product code are untouched.
