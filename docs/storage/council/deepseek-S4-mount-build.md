# S4-MOUNT-BUILD-R1 — read-only check of the mount build fix

- Read range: `05ef8cc3007241ec466a09c293301b19907851fe..deef2be0e7ffe712e2357b27b7f00179549a586e` on `fix/S4-mount-build`.
- Commits: `e218593` ("remove stray braces and distinguish refusal and transport failures") and `deef2be` ("declare rollback details before restore and match mount-point refusal"). `05ef8cc` is the PR 240 tip; parent of `deef2be` is `e218593`.
- Author Codex; this is a read-only review, no grade, no product-code edits, no push of product branches.

## Verdict

All four claims are present.

## 1. Stray braces removed; `var left` declared before use — present

- `backend/internal/storageapply/mountfs.go` `MakeDir`: the stray `}` after `return "", err` is gone (function now ends at line 236–237 with `return dirID(fi), nil` then `}`).
- `backend/internal/storageapply/planmount.go`: the stray `}` after `if create { return undo(m.path + " changed before the mount") }` is gone (line 294–296 now flows straight to the `SpecRdev` check at 297).
- `undo` (planmount.go:226) declares `var left []string` at line 228, before the `switch` whose `errFstabChanged` case appends to `left` (231).

## 2. Digest-mismatch wording per kind — present

`backend/internal/storageapply/plan.go` `Apply` (228–238) now switches on `req.Kind`:
- `KindPartitionGPT` → "the disk or partition layout changed since review" (no `/etc/fstab`).
- `KindMountExt4` → "the disk, mount settings or /etc/fstab changed since review" (names the table).
- `KindUnmount` → "the mount or /etc/fstab changed since review" (names the table).
- default (including `KindMkfsExt4`) → "the disk changed since it was reviewed" (no `/etc/fstab`, no layout).

Test `TestApplyRunsNothingWhenTheDiskChanged` (`storageapply_test.go`) asserts the format (mkfs) refusal does not contain "fstab" or "layout" (334–336) and the GPT refusal does not contain "fstab" (344).

## 3. Transport vs lost-reply distinction — present

- `backend/internal/brokerclient/client.go`: new `ErrNotSent = fmt.Errorf("%w: request not sent", ErrUnavailable)`, so `errors.Is(ErrNotSent, ErrUnavailable)` still matches. `CallWithArgs` returns `ErrNotSent` for a nil/empty socket (152) and for a dial failure (168), i.e. before any request is written.
- `backend/internal/api/mountapply.go` (103–112): `if !errors.Is(err, brokerclient.ErrNotSent) && !errors.As(err, &pe)` → `outcome_unknown` (502, "may or may not have been ..."). Otherwise the error goes to `errCode`/`writeOpError`; for `ErrNotSent` `errCode` returns `broker_unavailable` (`serviceops.go:98`) and `writeOpError` falls through to `brokerError` → 503 `broker_unavailable` (`capabilities.go:413–414`), which does not say "may or may not".
- Test `TestMountApplyTransportFailure` (`mountapply_test.go`) covers both: "dial failed" → 503 `broker_unavailable` without "may or may not"; "reply lost" (a request is read, then the connection drops) → 502 `outcome_unknown` with "may or may not".

## 4. "mounted over by hand" expectation and invariants — present

`TestMountPreStartRefusalNeverStops` (`planmount_test.go:505`):
- "mounted over by hand" now expects `"is already a mount point"` (518), matching `mountHost.MountPoint` (86–89) which returns `refuse(CodePolicy, p+" is already a mount point")` when a mount is present.
- The test still requires: `OutcomeFailed` and a message containing "nothing was mounted" (530); exactly two `systemctl daemon-reload` calls and nothing else (533–534); the foreign mount left in place (540–541); and the table restored exactly once (`h.restores == 1`, 543).

## Tests run

- `GOPROXY=off GOFLAGS=-mod=mod go test -count=1 ./internal/storageapply/` → `ok` (as non-root user `openbot`).
- `GOPROXY=off GOFLAGS=-mod=mod go test -count=1 -run TestMountApplyTransportFailure ./internal/api/` → `ok`.
- `./internal/brokerclient/` has no test files; the `errors.Is` wrapping was verified by reading `client.go`.

No grade. This is not a release.
