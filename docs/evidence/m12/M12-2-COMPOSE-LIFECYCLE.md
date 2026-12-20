<!-- SPDX-FileCopyrightText: 2026 The Homelab Control Authors -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# M12-2 Compose lifecycle and editor verification, 2026-12-19

Status is partial. The owner redirected testing to disposable Docker containers. No guest, host Docker endpoint or production project was used as a test target.

## Provenance

PR #218 landed at 74f9fe9e while testing was underway. The follow-up carries 588101cf as d6bb47ac on that base. The backend, frontend, Makefile, packaging and package tests are identical between those two commits. Graphify completed at both commits (7,976 and 7,980 nodes). The original GitHub Graphify result at e68bb971 reported no issues but flagged a stale index.

The unsigned amd64 package built with make deb at 588101cf had SHA-256
`74c31946e7ab3d833b022c428f7b9f7b353de53a4b446d138e09119b540d0b34`.
Tests used the GNU Rust target x86_64-unknown-linux-gnu.

| Disposable container | Native install, API, broker, retention and purge | Installed helper |
|---|---|---|
| Debian 13 | 42 passed, 0 failed | Passed |
| Ubuntu 26.04.1 | 42 passed, 0 failed | Passed |
| Ubuntu 26.10 | 42 passed, 0 failed | Passed |

Each restricted container had 1.5 CPUs, 1,536 MiB RAM, 256 PIDs, no bind mounts, no published ports and no host socket. After apt installation, the installed helper rejected trailing data, an apply without a digest, and a source request with no endpoint available. After purge the repository's tests/packaging/install-test.sh reinstalled the package, checked disabled helper sockets and marker permissions, ran the actual broker and API, and purged it again.

## Findings

- The destroy review counted anonymous volumes without binding their identities. The helper now hashes their sorted names and rejects same-count substitution. A test verifies that no destructive command runs.
- Literal masking could miss short, transformed and truncated values. Command diagnostics now stay inside the helper. Structured service and model reads exclude stderr. Clients should show exit status.
- Strict decoding rejects stray closing delimiters as well as extra JSON values.

The initial make check run passed lint, Go, 24 Rust tests, 46 release tests and installed security checks. Three frontend worker startups timed out. Repeating make test-frontend with VITEST_MAX_WORKERS=2 passed all 360 tests in 39 files and all 16 Node tests. The Go and production npm audits reported no vulnerabilities. The separate RustSec check at 5d94d31 used the existing RUSTSEC-2026-0459 exception expiring 2027-01-31. Local rpm, vercmp, pyspdxtools, REUSE and ShellCheck steps were unavailable.

## Open acceptance gates

The retained Debian 13 run for 47a90eba with docker.io 26.1.5 and Compose 2.26.1 reached Dockhand adoption. The unknown-owner fixture under /var/tmp/unk could not be opened with PrivateTmp enabled, then the harness dereferenced a missing token. Use a dedicated visible path outside the managed stacks root, require a successful review before apply and retain PrivateTmp. No pass is claimed for that run.

Booted-system socket activation, actual rootful and rootless lifecycle, Docker CE and distro engine runs, adoption drift, editor recovery and volume destruction refusal still need dedicated acceptance. Compose include and extends dependencies are outside the current file digest. Owner acceptance remains pending.
