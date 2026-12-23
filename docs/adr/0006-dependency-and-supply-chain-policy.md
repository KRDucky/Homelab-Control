# ADR-0006: Dependency and supply-chain policy

**Status:** Accepted for M0
> **Amended 2026-11-25 by [ADR 0016](0016-independent-project-webmin-removed.md):** the Upstream Webmin import rule no longer applies: `compat/webmin`, `webmin.lock` and `verify-upstream.sh` were removed.
**Date:** 2026-10-15
**Deciders:** Project owner

## Context
Upstream Webmin shipped a backdoor inserted on a compromised build server (CVE-2019-15231). The spec
requires provenance, dependency/license scans and signed artifacts, and forbids curl-pipe-shell and
silent third-party repositories.

## Decision
- **Go:** standard library only in M0 (`go.mod` has no `require`). Adding a module requires: a stated
  need, license check, maintenance/advisory review, pinned version in `go.sum`, and `govulncheck` in CI.
  `scripts/security-check.sh` fails if `go.mod` gains requirements without this ADR being updated.
- **npm:** exact versions in `package.json`, committed `package-lock.json`, installs with
  `npm ci --ignore-scripts` (no install-time scripts). Production dependencies are kept minimal
  (React, React DOM, fonts). `npm audit --omit=dev --audit-level=high` gates CI.
- **Reproducible builds:** `-trimpath -buildvcs=false -buildid=`, `CGO_ENABLED=0`, `SOURCE_DATE_EPOCH`
  from the commit; `scripts/repro-check.sh` builds twice from clean worktrees and compares hashes.
- **Upstream Webmin:** imported only from tagged releases via `git subtree --squash`; tree hash pinned in
  `compat/webmin.lock` and verified by `scripts/verify-upstream.sh`.
- **CI:** GitHub Actions pinned by full commit SHA once the workflow stabilises (M1), minimal
  `permissions:`; releases built only in CI from tags.
- **Host packages:** the product never adds repositories or runs vendor install scripts without explicit
  consent showing origin and key fingerprint (spec 06/07).

## Consequences
Slower to adopt libraries; much smaller audit surface. Revisit when the broker needs D-Bus or SQLite.

## Amendment 1 (2026-10-21): reviewed exception for the SQLite state store

**Decision (owner, D-1 option A):** `hc-api` and `hlctl` may use `modernc.org/sqlite`, a pure-Go SQLite driver. This is the only exception to "standard library only". `CGO_ENABLED=0` and reproducible builds stay as they are.

**Review recorded on 2026-10-21:**

| Item | Result |
|---|---|
| Need | ADR 0004 assigns non-secret state (sessions, audit, later jobs) to SQLite in M2. Option C (hand-written journals) would be done twice; option B (cgo) breaks the static, reproducible build. |
| Version | `modernc.org/sqlite v1.60.1` (tagged 2026-09-29), which bundles SQLite 3.53.4. It needs Go ≥ 1.26.0, so `go.mod` moves to `go 1.26.0`. CI and releases already use Go 1.26.11. |
| Module graph | 10 modules, listed with exact versions, licences and `go.sum` hashes in `backend/go-deps-allowlist.json`. 8 are linked into `hc-api` and `hlctl`: sqlite, libc, mathutil, memory, x/sys, google/uuid, go-humanize, bigfft. `go-isatty` and `go-strftime` are in the module graph only. |
| Licences | BSD-3-Clause (modernc, x/sys, uuid, bigfft), MIT (go-humanize). Bundled notices cover SQLite (public domain), musl libc (MIT), Go-derived code (BSD-3-Clause), go-netdb and nixpkgs (MIT), and mmap-go (BSD-3-Clause). All are compatible with GPL-3.0-or-later, and there is no copyleft or field-of-use restriction. |
| Provenance | Every module was fetched through `proxy.golang.org` and checked against `sum.golang.org`; `go.sum` is committed. Release source archives carry the module zips under `vendor-sources/go/download`, and the archive build runs offline from them (`GOPROXY=file://…`). |
| Vulnerabilities | `govulncheck v1.9.0` on go1.27.5 since 2026-12-18 (GO-2026-7037/7038/7039/7049/7051/7052 (net/http, http2, encoding/json, mime/multipart); go1.27.4 from 2026-11-27; before that go1.26.11, which fixed GO-2026-6859 / CVE-2026-97054). CI runs it on every change. |
| Privilege | **`hc-broker`, the root process, links no third-party module.** Neither does any `hc-*` helper, since they also run as root (HC-013 extended the check to every binary under `backend/cmd` except `hc-api` and `hlctl`). This is enforced by `scripts/check-go-deps.py`. Only the unprivileged `hc-api` and the CLI link the driver. |

**Enforcement:** `scripts/check-go-deps.py`, run in `make security` and CI, fails when any of the following happens:
- `go.mod` requires a module, or a version, that is not in the allow-list;
- a `go.sum` hash changes;
- the set of linked modules changes;
- `hc-broker` links any third-party module.

`scripts/gen-sbom.py` and `scripts/gen-third-party-notices.py` list each module and its licence and notice files. `scripts/release-tool.py verify` fails if a module's source is missing from the release source archive.

**Changing the list:** adding or upgrading a module repeats this review and updates the allow-list in the same PR. Dependabot-style automatic bumps are not accepted.

## Amendment 2 (2026-10-23): UI font packages (HCIS migration step 2)

**Decision (owner, HCIS step 2 authorization 2026-10-23):** the web UI bundles Inter and JetBrains Mono
from `@fontsource-variable/inter` and `@fontsource-variable/jetbrains-mono`, replacing
`@fontsource-variable/archivo`. The owner's font licensing policy (2026-10-22,
`docs/ui/hcis/BRAND-BOOK.md` › Typography) governs which fonts may be bundled.

**Review recorded on 2026-10-23:**

| Item | Result |
|---|---|
| Need | HCIS typography: Inter for the interface, JetBrains Mono for logs, code, paths and identifiers. System stacks stay as fallbacks. |
| Versions | Both `5.3.0` (published 2026-07-19), exact in `package.json`; lockfile `integrity` sha512. Fonts inside: Inter 4.001, JetBrains Mono 2.211 (name table `version`), from the Google Fonts sources (`metadata.json`). |
| Contents | CSS with `@font-face` rules and `.woff2` files only. No JavaScript, no `dependencies`, no install scripts (and installs run with `--ignore-scripts`). Only `wght.css` is imported, so the opsz and italic files are not bundled. |
| Licences | OFL-1.1 for both: package `LICENSE` and every bundled file's name-table copyright checked. No Reserved Font Name is declared. Bundling with GPL-3.0-or-later software and redistribution in packages are permitted; selling the fonts alone is not. |
| Notices | `THIRD-PARTY-NOTICES.md`, DEP-5 `copyright` and the SBOM are regenerated from the installed packages; CI drift checks enforce them. |
| Network | Self-hosted: Vite emits the files into the bundle and `hc-api` serves them from its own origin (CSP `font-src 'self'`). No font CDN. |
| Vulnerabilities | `npm audit --omit=dev --audit-level=high`: 0 vulnerabilities (2026-10-23). |

Adding or replacing a font repeats this review and the policy checks in the same PR.

## Amendment 3 (2026-11-05): OpenID Connect login libraries (proposed, for supervisor/owner review)

**Withdrawn 2026-12-21:** OIDC is removed (ADR 0018, owner: "no OIDC etc."), and with it these three
modules: they are no longer in `go.mod`, the allowlist, the SBOM or the notices. Kept as history.

**Decision (proposed):** `hc-api` uses `github.com/coreos/go-oidc/v3` for discovery and ID token verification,
`golang.org/x/oauth2` for the authorization-code exchange with PKCE, and `github.com/go-jose/go-jose/v4` (a go-oidc
dependency) for JWS/JWK, rather than hand-written JWT handling. Owner direction 2026-11-05: OIDC login in the working
skeleton, "use a maintained OIDC/OAuth implementation". Design: `docs/security/OIDC-SSO.md`.

| Item | Result |
|---|---|
| Need | A single administrator-configured OIDC provider can sign users in to their existing local accounts. JOSE signature verification is security-critical and must not be hand-written. |
| Versions | `go-oidc v3.21.0` (2026-09-01), `x/oauth2 v0.37.0` (2026-08-25), `go-jose v4.1.7` (2026-10-30). go-oidc only needs go-jose v4.1.4; v4.1.7 is selected because v4.1.5–v4.1.7 fixed GHSA advisories (JWS/JWE limits, header presence, JSON depth, RSA size). v4.1.8+ adds ML-DSA, which is not needed. |
| Module graph | 3 new modules, all linked (`hc-api`, and `hlctl` because it imports `internal/api`). `x/oauth2` requires `cloud.google.com/go/compute/metadata`, but that module is outside the pruned graph: it is not in `go.sum` and not linked. The test-only package `internal/oidclogin/testidp` is not linked. |
| Licences | Apache-2.0 (go-oidc, go-jose; go-oidc ships a CoreOS NOTICE, which is reproduced), BSD-3-Clause (x/oauth2). Apache-2.0 is compatible with GPL-3.0-or-later. `THIRD-PARTY-NOTICES.md`, DEP-5 `copyright` and the SBOM were regenerated. The generator now maps Apache-2.0 to its DEP-5 name and skips the licence's appendix template when it looks for the copyright holder; for the two Apache modules the holder comes from the allow-list `copyright` field. |
| Provenance | Fetched through `proxy.golang.org` and checked against `sum.golang.org`; the hashes are in `go.sum` and the allow-list. |
| Vulnerabilities | Go vulnerability DB 2026-11-05: no entry affects these versions. go-jose's v4 entries GO-2024-2631, GO-2025-3485 and GO-2026-4945 are fixed at or before v4.1.4, and x/oauth2's GO-2025-3488 is fixed in v0.27.0. `govulncheck` runs in `make security`. |
| Privilege | `hc-broker` still links no third-party module (`scripts/check-go-deps.py`). |
| Network | The libraries make outbound HTTPS calls to the configured issuer only. hc-api uses one client for these: 10 s timeout, no redirects, TLS 1.2 or later, and response bodies capped at 1 MiB. |

## Amendment 4 (2026-11-16): Rust audit-retention worker with SQLx

**Status: Accepted 2026-11-20 by the project owner.** The time-limited advisory exception and gate below
remain in force; acceptance does not add retention for the broker log or operation journal.

**Decision:** the audit-retention worker `hc-audit-retention` (`backend/audit-retention/`) is a
Rust binary that reads and prunes `audit_events` in `state.db` through SQLx (owner direction: database
access for retention in Rust with SQLx). The Go `state` package keeps owning the schema and its migrations;
the worker never migrates and refuses any schema version but 3. Design and failure handling:
`docs/security/AUDIT-LOG.md` ("Retention").

| Item | Result |
|---|---|
| Need | Bounded audit storage (≤ 365 days live, ≤ 60 calendar months in total, early archiving above a size threshold) with the hash chain verifiable across archives and the live database. |
| Choice | `sqlx =0.8.6` (`sqlite`, `runtime-tokio`; no macros, no migrations, no other databases), `tokio` (`rt`), `serde`/`serde_json` (`raw_value`), `sha2`, `flate2` (`rust_backend`, pure Rust), `tar` (no default features), `libc`. Time handling, the Go record encoding and the RFC 3339 parser are local code. |
| Crate graph | 125 packages in `Cargo.lock` (all platforms), 101 compiled into the binary for `x86_64-unknown-linux-musl`, 8 proc-macros, 16 build-only or other-platform. Reviewed list with checksums, licences and linked flags: `backend/audit-retention/rust-deps-allowlist.json`; `scripts/check-rust-deps.py` (security gate) fails on any difference from `Cargo.lock` or `cargo tree`. No git or path dependencies. |
| Licences | Linked crates: MIT OR Apache-2.0 (most), MIT, Unicode-3.0 (ICU), Zlib, BSL-1.0, 0BSD/Unlicense alternatives, SQLite (public domain, bundled). All permissive and compatible with GPL-3.0-or-later. `crc-catalog` 2.5.0 ships no licence file: MIT elected from its declared `MIT OR Apache-2.0` (recorded in the allow-list). `THIRD-PARTY-NOTICES.md`, DEP-5 `copyright` and the SBOM (pkg:cargo, SHA-256) are generated from the allow-list and the crate sources. |
| Provenance | crates.io, checksums in the committed `Cargo.lock`; builds use `--locked`. Release source archives carry every crate under `vendor-sources/cargo` (`cargo vendor --versioned-dirs`) and build offline; `scripts/release-tool.py verify` requires them. |
| Toolchain | Rust `RUST_VERSION` in `packaging/release/toolchain.env` (1.100.0), equal to `backend/audit-retention/rust-toolchain.toml` (policy test). CI and release builds install it with the runner's rustup (no installer script). Static `x86_64-unknown-linux-musl` binary; the bundled SQLite C source is compiled with `musl-gcc`. |
| Reproducibility | `--remap-path-prefix`/`-ffile-prefix-map` map the source tree to `/src` and crate sources (registry or vendored) to `/crates`; one codegen unit, LTO, stripped. Verified locally: a registry build and an offline vendored build in another directory with another `CARGO_HOME` were byte-identical. `make repro-check` and the release dry run compare it with the Go binaries. |
| Vulnerabilities | `scripts/check-rust-advisories.py` checks `Cargo.lock` against the RustSec advisory database (CI fetches it) in `make security`; exceptions only through `rust-advisory-exceptions.json` with a named approver and an expiry. |
| Privilege | Runs as `homelab-control` (the state database owner), never as root (refused), from a sandboxed oneshot unit with no capabilities and no network. `hc-api` and `hc-broker` link no Rust code. |

**Blocking (2026-11-16):** RUSTSEC-2026-0459 (CVE-2026-119375) affects the SQLite bundled by
`libsqlite3-sys` 0.30.1, and no released sqlx accepts a fixed `libsqlite3-sys` (≥ 0.39): sqlx 0.8.6 needs
`^0.30`, sqlx 0.9.0 needs `< 0.38`. The worker refuses the advisory's precondition (a `-wal` whose page size
differs from the database's). The owner approved the time-limited exception in `rust-advisory-exceptions.json` on
2026-11-16 (expires 2027-01-31); the gate fails again after that date unless sqlx ships a compatible
release or the exception is renewed.

## Amendment 5 (proposed, 2026-12-20) Offline Compose analysis

For the standalone environment analyzer, the owner requested native Compose support and waived
ADR 0017's parser restriction. Interpolation references, source lines and unexpanded defaults
must survive parsing. Running the CLI would also cross the offline analysis boundary.

Use the Compose Specification project's compose-go v2.18.0 dotenv and template packages
(Apache-2.0), which require Go 1.26.11. Use the YAML organization's go.yaml.in/yaml/v4
v4.0.0 (Apache-2.0) for source nodes. Both are maintained upstream and compatible with
GPL-3.0-or-later. The template package imports logrus v1.10.1 (MIT, maintenance mode).
Supply explicit lookups, disable substitution logging and discard upstream error text.
Go module tidy also requires go.yaml.in/yaml/v3 v3.0.6 (MIT and Apache-2.0, security
maintenance) through logrus tests. The allowlist pins all four hashes. None is linked
into a shipped command. Revisit notices and linkage before integrating a command.
Keep govulncheck and the broker dependency check in CI. The initial package scan
reported no reachable vulnerabilities.
