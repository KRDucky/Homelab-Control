# DeepSeek read-only check: S2 pin round 2

- **Agent:** ANALYST / DeepSeek (task S2-pin-r2)
- **Checked commit:** `0748c4c3de82109ad73fcd12cee9fdb4627d76e9` on `origin/feat/storage-c31-pin` (PR 239)
- **Parent:** `f2d651dc1987180bc7a3d72948eb5f3f372769ac`
- **Verdict:** all three claims are **closed** (present as described). Findings are from reading the
  code and running the package tests, not from the commit message.

## Claim 1 — lost identity says "no longer reports": closed

`backend/internal/storageapply/plan.go`, `classify`:

- `:245` `reports := slices.Contains(after.Identities, p.key)`
- `:256` `case !reports && exit == 0:` → `OutcomeUncertain`, `"... exited 0, but the disk no longer
  reports the reviewed identity as its own, so the result is not verified."`
- `:258` `case !reports:` → `OutcomeUncertain`, `"... failed and the disk no longer reports the
  reviewed identity as its own, so the result is not verified."`

When the disk no longer reports the reviewed identity the result is uncertain and the sentence says
the disk no longer reports that identity.

## Claim 2 — shared identity says "another disk also reports", not "disappeared": closed

`backend/internal/storageapply/plan.go`, `classify`:

- `:246` `_, shared := after.Shared[p.key]`
- `:260` `case shared && exit == 0:` → `OutcomeUncertain`, `"... exited 0, but another disk also
  reports the reviewed identity, so the result cannot be tied to one disk and is not verified."`
- `:262` `case shared:` → `OutcomeUncertain`, `"... failed, and another disk also reports the
  reviewed identity, so the result cannot be tied to one disk and is not verified."`

The `shared` cases sit after the `!reports` cases, so a disk that still reports its identity while
another disk also reports it gets the "another disk also reports" sentence, which does not claim the
identity disappeared. The outcome is uncertain in both. (The `!reports` cases are tried first, so a
disk that lost the identity while another also reports it still says "no longer reports" — accurate,
and not part of this finding.)

Test `TestApplyIsUncertainWhenTheIdentityChanged` now carries a per-case `words` field and asserts
`now shared` contains "another disk also reports" and does not contain "no longer reports", while
`identity gone` / `no identities` contain "no longer reports". It passes.

## Claim 3 — which kinds this commit's classify covers: closed as stated

`backend/internal/storageapply/plan.go` at `0748c4c3` still handles only two kinds:

- `:88` `case KindPartitionGPT:` (sfdisk, reaches the `default` success branch)
- `:93` `case KindMkfsExt4:` (reaches the `case p.tool == "mkfs.ext4"` success branch at `:266`)

So this commit's two-sentence `classify` covers the partition table and `mkfs.ext4` only. It does
**not** cover `mkfs.xfs`, `mkfs.btrfs`, or the LVM RAID path: those live on the other branches, and
this commit is not in them (`merge-base --is-ancestor 0748c4c3` is false for `2c9c3a29`
feat/storage-s4-mount, `a66603b4` feat/storage-s3-lvm, and `ee5149ab` feat/storage-s4-mkfs). Those
branches still carry the older single-sentence `!ours` wording; treat them as not updated.

## Accepted residual

The short moment between the open-file scan and the command start remains the stated accepted
residual; this check does not reopen it.

## Evidence

Ran (non-root, `GOPROXY=off`, fixture trees and `FakeHost` only, no host disk, no mkfs/mount/LVM):

```
cd backend && GOPROXY=off go test -count=1 ./internal/storageapply/
```

Result: `ok homelab-control/backend/internal/storageapply`; `TestApplyIsUncertainWhenTheIdentityChanged`
runs and passes individually under `-run`.

Read-only; only this new file is written. `COUNCIL.md`, product code and the ADR are untouched.
