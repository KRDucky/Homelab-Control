# DeepSeek read-only check: S2 pin merge-forward

- **Agent:** ANALYST / DeepSeek (task S2-pin-merge)
- **Checked commit:** `ee5149ab91730092dae88064e25d3750f3791727` on `origin/feat/storage-s4-mkfs` (PR 242)
- **Merge chain:** `f2d651d` → `2c9c3a29` (s4-mount, PR 240) → `a66603b4` (s3-lvm, PR 241) → `ee5149ab` (s4-mkfs, PR 242)
- **Earlier note:** `fb318ae` covered only `f2d651d`; this note checks the rules survive the
  merges into the multi-tool tip. Findings are from reading the code at `ee5149ab` and running
  the package tests, not from the commit messages.

## Claim 1 — the open-file rule is unchanged: closed

`backend/internal/storageapply/pin.go` is byte-identical to `f2d651d` (blob hash
`4f2fe1a510430be595d12a777f3d36525299b257` at both commits), so there is no diff to report.

The rule stands at `pin.go:143-150`:

- `:143` `rdev, ok, err := rdevOf(dir + "/" + l.Name())`
- `:145-146` `case errors.Is(err, fs.ErrNotExist): continue` — a just-closed file is skipped.
- `:147-150` `case err != nil: return "", refuse(CodeUnavailable, "could not check the open files
  of process "+e.Name()+"; nothing was written")` — any other stat error (EIO, ENOMEM, EACCES)
  refuses the pin.

Tests pass: `TestPinRefusesAnOpenFileThatCannotBeChecked` (EIO/ENOMEM refuse, ENOENT skips) and
`TestApplyRunsNothingWhenAnOpenFileCannotBeChecked`.

## Claim 2 — classify ties exit 0 to the reviewed identity, for GPT and all three mkfs: closed

`backend/internal/storageapply/plan.go`, `classify`:

- `:284` `same := afterErr == nil && after.BlockDevice && after.Rdev == p.facts.Rdev &&
  !after.Mounted && !after.HasHolders`
- `:288` `_, shared := after.Shared[p.key]`
- `:289` `ours := same && slices.Contains(after.Identities, p.key) && !shared`
- `:299` `case !ours && exit == 0:` → `OutcomeUncertain` ("exited 0, but the disk no longer
  reports the reviewed identity as its own")
- `:301` `case !ours:` → `OutcomeUncertain`
- `:305` `case strings.HasPrefix(p.tool, "mkfs."):` → the mkfs success branch

Coverage by kind: a partition table (`sfdisk`) reaches the `default` success branch, and
`mkfs.ext4`, `mkfs.xfs` and `mkfs.btrfs` all match the `strings.HasPrefix(p.tool, "mkfs.")` branch
(the tip changed `p.tool == "mkfs.ext4"` into that prefix test, and `grammar.go` lists all three in
`mkfsTools`). In every case the success branch sits after the `!ours` cases, so exit 0 is a success
only while `ours` holds — same device number, the disk still reports the reviewed identity, and no
other disk reports it. `classify` is reached only on the non-mount, non-LVM path (`Apply` routes
`p.mount` to `applyMount` and `p.lvm` to `applyLVM`).

Test passes: `TestApplyIsUncertainWhenTheIdentityChanged` (identity gone / no identities / now
shared, for both `gptReq()` and `mkfsReq()`).

## Claim 3 — planlvm.go stillOurs checks every disk after the LV read-back: closed

`backend/internal/storageapply/planlvm.go`:

- `:403-405` after `checkLV` returns the LV UUID, `for _, d := range disks { if err :=
  stillOurs(host, d); err != nil { return finish(OutcomeUncertain, "the volume group and logical
  volume read back, but "+err.Error()+", so the result is not verified. Nothing further was run.") } }`.
  `disks` is `l.disks` plus the cache SSD when present.
- `:441-449` `stillOurs`:
  - `:443` `if err != nil || !after.BlockDevice || after.Rdev != d.rdev { return ... "could not be
    read back as the same device" }` — the device number must be kept.
  - `:446` `if _, shared := after.Shared[d.key]; shared || !slices.Contains(after.Identities, d.key)
    { return ... "no longer reports the reviewed identity as its own" }` — the disk must still
    report the reviewed identity, and no other disk may report it.
  - There is no `HasHolders` rejection; the comment at `:438-440` states holders are expected now
    (the new LV), matching the claim.

Test passes: `TestLVMIsUncertainWhenADiskIdentityChanged` ("identity gone" and "now shared" both
return `OutcomeUncertain` naming the disk and "no longer reports the reviewed identity").

## Accepted residual

The short moment between the open-file scan and the command start remains the stated accepted
residual; this check does not reopen it.

## Evidence

Ran (non-root, `GOPROXY=off`, fixture trees and `FakeHost` only, no host disk, no mkfs/mount/LVM):

```
cd backend && GOPROXY=off go test -count=1 ./internal/storageapply/
```

Result: `ok homelab-control/backend/internal/storageapply`; the regression tests for all three
claims run and pass individually under `-run`.

Read-only; only this new file is written. `COUNCIL.md`, product code and the ADR are untouched.
