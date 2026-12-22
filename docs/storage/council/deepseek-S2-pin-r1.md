# DeepSeek read-only check: S2 pin round 1

- **Agent:** ANALYST / DeepSeek (task S2-pin-r1)
- **Checked commit:** `f2d651dc1987180bc7a3d72948eb5f3f372769ac` on `origin/feat/storage-c31-pin` (PR 239)
- **Parent:** `98018c0ec2ab63ce0795e2b3c23bcb306c03f516`
- **Verdict:** both described behaviors are **closed** (present as described). Findings below are
  from reading the code at `f2d651d` and running the package tests, not from the commit message.

## Claim 1 — an unchecked open file refuses the pin, except a just-closed file: closed

`backend/internal/storageapply/pin.go`, `openers`, the per-fd scan:

- `:143` `rdev, ok, err := rdevOf(dir + "/" + l.Name())`
- `:145-146` `case errors.Is(err, fs.ErrNotExist): continue` — a file that just closed or a
  process that exited is skipped, exactly as described.
- `:147-150` `case err != nil: return "", refuse(CodeUnavailable, "could not check the open files
  of process "+e.Name()+"; nothing was written")` — any other stat error, so `EIO`, `ENOMEM` and
  `EACCES`, now refuses the pin instead of being skipped.

Before this commit only `fs.ErrPermission` refused; other errors fell through and the disk could
be reported free. The new `switch` closes that gap and keeps `ENOENT` as the one skip.

Regression tests (both pass):
- `pin_test.go` `TestPinRefusesAnOpenFileThatCannotBeChecked`: `EIO` and `ENOMEM` both refuse with
  `CodeUnavailable` and the `nothing was written` text; `ENOENT` still skips and the pin succeeds.
- `pin_test.go` `TestApplyRunsNothingWhenAnOpenFileCannotBeChecked`: with an `EIO` on one fd, both
  the GPT and ext4 requests run zero commands.

## Claim 2 — exit 0 is success only while the reviewed identity holds: closed

`backend/internal/storageapply/plan.go`:

- `:120` `p.facts.Rdev, p.related, p.key = fact.Rdev, fact.Related, key` records the reviewed
  identity key (`identityKey` of the plan's kind/value).
- `:241` `same := afterErr == nil && after.BlockDevice && after.Rdev == p.facts.Rdev &&
  !after.Mounted && !after.HasHolders` — the device number and state match the review.
- `:245-246` `_, shared := after.Shared[p.key]` then
  `ours := same && slices.Contains(after.Identities, p.key) && !shared` — the disk must still
  report the reviewed identity itself and no other disk may report it.
- `:256` `case !ours && exit == 0:` returns `OutcomeUncertain` ("exited 0, but the disk no longer
  reports the reviewed identity as its own").
- `:258` `case !ours:` returns `OutcomeUncertain` (the non-exit-0 variant).

So a disk that kept its device number (`same` true) but lost the identity (`Identities` no longer
contains `p.key`) or shares it (`Shared[p.key]` set) is `uncertain` even on exit 0. `classify` is
shared by both kinds (`Apply` calls it unconditionally; the `mkfs.ext4`/default success branches
sit after the `!ours` cases), so the rule applies to GPT and ext4 alike.

Regression test (passes):
- `storageapply_test.go` `TestApplyIsUncertainWhenTheIdentityChanged`: for `identity gone`,
  `no identities`, and `now shared` after-states, both `gptReq()` and `mkfsReq()` return
  `OutcomeUncertain` with the "no longer reports the reviewed identity" message while
  `ExitCode == 0`; the unchanged case still returns `OutcomeSucceeded`.

## Accepted residual

The short moment between the open-file scan and the command start (a program that opens the disk
after the scan) remains the stated accepted residual in `docs/adr/0019-storage-write-helper.md`.
This check does not reopen it.

## Evidence

Ran (non-root, `GOPROXY=off`, fixture trees only, no host disk, no mkfs/mount):

```
cd backend && GOPROXY=off go test -count=1 ./internal/storageapply/
```

Result: `ok homelab-control/backend/internal/storageapply`; the three new regression tests above
run and pass individually under `-run`.

Read-only; only this new file is written. `COUNCIL.md`, product code and the ADR are untouched.
