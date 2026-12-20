<!-- SPDX-FileCopyrightText: 2026 The Homelab Control Authors -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# M12-2 onboarding and permissions verification, 2026-12-19

Checkpoint only. The owner redirected testing from QEMU to disposable Docker containers. No guests were changed.

## Branch and artifact identity

After #218 landed, #217 integrated main at 74f9fe9e. The combined commit 74e82d6d537cf3e558f319c08576dae7b6fe780e retains both helpers, one docker.configure scope and both operation sets. ADR 0008 amendments 23 (Compose) and 24 (permissions) are proposed. Graphify completed at 17c60174 (7,943 nodes) and 74e82d6d (8,161 nodes). The original hosted check at e8f0cb32 reported no blocking issue. Its formal verifier could not handle three functions.

The unsigned amd64 package built by make deb at 74e82d6d used Rust target x86_64-unknown-linux-gnu. The SHA-256 verified inside all three containers was
`2057deb4a751ce2b587abb88bf003b203b8ae2dd5776208dc35d83a4a6e6a752`.

| Installed system | Package checks passed | Failed | Extra helper checks |
|---|---:|---:|---|
| Debian 13 | 44 | 0 | Passed |
| Ubuntu 26.04.1 | 44 | 0 | Passed |
| Ubuntu 26.10 | 44 | 0 | Passed |

## What ran

Each isolated container had 1.5 CPUs, 1,536 MiB RAM, a 256 PID limit, no host mounts, no host socket and no published ports. After native installation the helper scanned a configured test root, applied mode 0644 to a regular file using the scanned state, skipped a link to a file outside the root and preserved the outside mode 0600. Trailing malformed input was rejected. A first combined attempt collided with an earlier fixture. Successful runs used fresh directories on Ubuntu and a replacement Debian container.

After purge, tests/packaging/install-test.sh reinstalled the package and verified 22 unit files, packaged markers, disabled helper sockets, broker and API behavior, sessions, retention and audit verification and final removal. The earlier permissions-only package at 17c60174 passed 42 checks per distro.

## Code checks and findings

- Multiply linked regular files are refused directly and skipped during recursive walks. Tests cover a link added after review. There is no atomic exclusion of concurrent link creation during a syscall.
- The helper requires exactly one JSON document before root resolution. The combined guard, broker, API, auth and helper tests passed.
- Initial frontend worker timeouts cleared at VITEST_MAX_WORKERS=2. The combined make check passed with that limit, including lint, Go tests, 24 Rust tests, 360 Vitest tests, the Node suites and 46 release tests. Go vulnerability and production npm scans reported no vulnerabilities. RustSec at 5d94d31 used the existing RUSTSEC-2026-0459 exception through 2027-01-31.
- rpm, vercmp, pyspdxtools, REUSE and ShellCheck were unavailable locally.

## Remaining acceptance

The retained cb7e0958 Debian VM run stopped on a refused API connection. No earlier Ubuntu VM pass is claimed. Containers ran without systemd as PID 1. Boot-time socket activation, sandbox enforcement, cross-mount behavior, installed privileged end-to-end flows and real rootless and rootful engines with both Docker sources remain unverified. Proxy-network creation belongs with the M12-3 networks work. No owner acceptance or production activation is implied.
