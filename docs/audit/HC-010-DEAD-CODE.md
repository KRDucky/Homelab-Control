<!-- SPDX-FileCopyrightText: 2026 The Homelab Control Authors -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# HC-010 dead code and legacy artifact audit

Base `1683de5fca73573d4eb043246b13c5963888492c`. The audit covered tracked
paths including sparse paths, Go unused symbols on Linux amd64, TypeScript
unused locals and parameters, and legacy Webmin references. These checks
cannot prove reachability across every build tag, dynamic entry point or
external consumer.

## Confirmed findings

* Staticcheck U1000 reported only the LVM test helpers `fixtureRoot` and
  `writeLV` and the Kubernetes test predicate `all`. Source search and the
  base Graphify index found no calls. Removed the helpers and retained the
  scope-specific permission tests.
* Graphify still excluded the former upstream subtree from both the changed
  paths and the committed archive after ADR 0016. No current tracked path
  was hidden. A disposable two-commit Git fixture with a tracked
  `compat/reader.go` reproduced the omission. Removed both exclusions.
  The regression uses real Git and tar and substitutes only AST extraction.
  Sparse developer checkouts can still omit the directory.

## Retained intentionally

Keep the ignored `hc-api -legacy-url` upgrade flag, package inventory guards,
negative route tests and dated audit records. Keep the embedded web UI
fallback and platform fixtures. Standalone packages and the tested
ContainerIdentity component have independent contracts. Missing application
imports alone are insufficient evidence for removal.

## Local verification

Run from `backend/` as an ordinary user on Go 1.27.5.

```sh
staticcheck -checks=U1000 ./...
go vet ./...
go test -count=1 -cover ./internal/lvminfo ./internal/platform/kubernetes
go test -race -count=1 ./internal/lvminfo ./internal/platform/kubernetes ./internal/guard
```

All passed after cleanup. All 13 top-level tests in the two edited packages
remained, with unchanged statement coverage of 92.2% for LVM and 84.2% for
Kubernetes. With identical embedded assets, builds using
`CGO_ENABLED=0 go build -buildvcs=false -trimpath -ldflags '-s -w -buildid='`
for each command compared byte-for-byte equal with the base. The API was
14,995,580 bytes and the broker 5,697,660 bytes. No runtime savings claimed.

From the repository root, `python3 -m unittest discover -s tests/release -p test_graphify_review.py`
passed all seven tests after the new regression failed against the base script.
For the same base checkout, 31 single calls to `changed_files("HEAD^")` with
Python timeit gave medians of 1.02 ms before and 1.08 ms after, including
Git process startup. This measures local diff discovery only. No installed
system or hardware validation was performed.
