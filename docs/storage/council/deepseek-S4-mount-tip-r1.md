# S4-mount-tip-r1 — read-only check of the mount tip (one-line undo fix)

- Read target: `606d8ba1b4473cf1b3413caa6861d6eefc11eca2` on `origin/feat/storage-s4-mount` (PR 240). Parent `05ef8cc3007241ec466a09c293301b19907851fe`. Not on main. Merge base with `origin/main` (`eb79912`) is `aac08377`, so this tip does not contain the current main copy.
- The commit's own diff is one line in `backend/internal/storageapply/planmount.go` (the `undo` fstab-changed case now declares `left := []string{...}` instead of appending to a list declared later).
- The score 90 covers only local merge `574cc41`, not `606d8ba`. ADR 0019 stays Proposed. This is not a release. No grade.

## Verdict

Claims 1–3 are present. Claim 4 (build status): the package does **not** build, and I did not fix it.

## 1. Only change is that one line — present

`git diff 05ef8cc..606d8ba --stat` shows only `backend/internal/storageapply/planmount.go`, one insertion and one deletion (the single `left := []string{...}` line). No other file changed.

## 2. fstab-changed message and directory report preserved — present

`backend/internal/storageapply/planmount.go` `undo` (229–234): the `errFstabChanged` case sets `left := []string{"/etc/fstab had been changed by someone else, so its new line was left in place"}` (230) and still appends the directory report via `if d := removeDir(); d != "" { left = append(left, strings.TrimPrefix(d, "; ")) }` (231–233), then returns `strings.Join(left, ", and ")` (234).

## 3. Post-restore empty/uncertain paths preserved — present

`planmount.go` (238–248): after a successful restore, `var left []string` (238); a failed `systemctl daemon-reload` appends (239–241) and a directory that could not be removed appends (242–244). A non-empty `left` returns `OutcomeUncertain` with "…was restored, but…" (245–247); an empty list returns `OutcomeFailed` with "…was restored and nothing was mounted" (248).

## 4. Build status — does not build

`GOPROXY=off GOFLAGS=-mod=mod go build ./internal/storageapply/` (non-root, user `openbot`) fails with two syntax errors, both from the stray closing braces inherited from the parent `05ef8cc` and not touched by this one-line commit:

- `internal/storageapply/mountfs.go:237:2: syntax error: non-declaration statement outside function body` (the `return dirID(fi), nil` after the stray `}` in `MakeDir`).
- `internal/storageapply/planmount.go:298:2: syntax error: non-declaration statement outside function body` (the `SpecRdev` check after the stray `}` in `applyMount`).

I did not fix these; this is a read-only review. The one-line change does not address the stray braces.

## Tests run

Only the non-root `go build` above. No `make check`, VM, or host-disk/tank access. No grade, no product-code edits, no push of product branches.
