# DeepSeek read-only check: S2 pin LVM wording

- **Agent:** ANALYST / DeepSeek (task S2-pin-lvm)
- **Checked commit:** `566e115d22d32ad92dc5aa0fd5d148ef4bdbdd6b` on `origin/feat/storage-s3-lvm` (PR 241)
- **Parent:** `8e97e960f799159419262739b77278c28fddf6f3`
- **Verdict:** all three claims are **closed** (present as described). Findings are from reading the
  code and running the package tests, not from the commit message.

## Claim 1 — a disk that lost the identity says "no longer reports": closed

`backend/internal/storageapply/planlvm.go`, `stillOurs`:

- `:446-447` `if !slices.Contains(after.Identities, d.key) { return fmt.Errorf("%s no longer
  reports the reviewed identity as its own", d.byID) }`

The caller in `applyLVM` wraps this into `OutcomeUncertain` (`"the volume group and logical volume
read back, but "+err.Error()+", so the result is not verified."`), so the disk stays unverified and
the message says it no longer reports that identity.

## Claim 2 — a disk whose identity is also reported says "another disk also reports": closed

`backend/internal/storageapply/planlvm.go`, `stillOurs`:

- `:449-450` `if _, shared := after.Shared[d.key]; shared { return fmt.Errorf("another disk also
  reports the reviewed identity of %s, so the result cannot be tied to one disk", d.byID) }`

This check comes after the `:446` missing-identity check, so it fires only when the disk still
reports the identity (`Identities` contains `d.key`) while another disk also reports it. The sentence
says "another disk also reports" and does not say the identity disappeared. The outcome is uncertain.

The change splits the previous single check (`shared || !Identities`) into two, so a cloned/multipath
identity no longer gets the "no longer reports" wording.

Test `TestLVMIsUncertainWhenADiskIdentityChanged` now maps `"identity gone"` →
`"no longer reports the reviewed identity"` and `"now shared"` →
`"another disk also reports the reviewed identity"`, and asserts the `now shared` case does not
contain "no longer reports". It passes.

## Claim 3 — both sentences present at a7eabaf; mount tip lacks the change: closed

- At `a7eabaf7fcfaa5c4f044a289602ae46d44b0e74a` (feat/storage-s4-mkfs, PR 242), `stillOurs` has the
  same two branches at the same lines (`:446-447` "no longer reports", `:449-450` "another disk also
  reports"). `566e115d` is an ancestor of `a7eabaf`, so both sentences are present there.
- The mount tip `f469baa8691754031c3bfe054be606589e5aa140` does not contain this planlvm change:
  `566e115d` is not its ancestor, and its `backend/internal/storageapply/` tree has no LVM files
  (no `planlvm.go`; it carries `mount.go`, `planmount.go`, `mountfs.go` instead). So `stillOurs` and
  its two-sentence wording are absent there.

## Accepted residual

The short moment after the open-file check remains the stated accepted residual; this check does not
reopen it.

## Evidence

Ran (non-root, `GOPROXY=off`, fixture trees and `FakeHost` only, no host disk, no LVM):

```
cd backend && GOPROXY=off go test -count=1 ./internal/storageapply/
```

Result: `ok homelab-control/backend/internal/storageapply`; `TestLVMIsUncertainWhenADiskIdentityChanged`
runs and passes individually under `-run`.

Read-only; only this new file is written. `COUNCIL.md` and product code are untouched.
