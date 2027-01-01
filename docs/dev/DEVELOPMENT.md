# Development guide

## Historical M2 working rule (owner, 2026-11-20)

The following two paragraphs record the M2 context. For current authorization and testing, see the [shared instructions](SHARED-AGENT-INSTRUCTIONS.md).

Keep changes small. Do not over-engineer. A system-account login over HTTPS is enough for this LAN app. Hostname and timezone go through `hostnamectl` and `timedatectl` only. The last M2 acceptance step is a cleanup of code that is already there: no new features and no new architecture. On a disposable test VM, force power-off if ACPI shutdown is ignored, then continue. Until M2 is production ready, decide and proceed; do not stop to ask.

Develop on Debian and Ubuntu. Fedora and Arch are not part of this release. Return to those versions after the Debian/Ubuntu production release. Ignore SELinux. The storage-probe AppArmor profile already exists; add another only if a Debian or Ubuntu run shows it is not enough.

## Requirements
| Tool | Toolchain | Notes |
|---|---|---|
| Go | 1.27.5 (CI and releases, exact pin in `packaging/release/toolchain.env`; the hc-go-dev runner uses it; older local toolchains fetch it with `GOTOOLCHAIN=go1.27.5`) | `go.mod` requires ≥ 1.26.11. Third-party modules only from the reviewed allow-list `backend/go-deps-allowlist.json` (ADR 0006 amendment 1); `hc-broker` stays standard-library only. Release/CI builds must use a *supported* Go line so stdlib security fixes apply; govulncheck in CI fails otherwise. |
| Node.js / npm | 26.13.0 / 11.20.0 (CI and releases, exact pin in `packaging/release/toolchain.env`; the hc-ui-dev runner uses Node 26) | Node ≥ 22 still builds; CI uses the pin. |
| Rust and Cargo | See [release pins](../../packaging/release/toolchain.env) | The [toolchain file](../../backend/audit-retention/rust-toolchain.toml) selects the musl target, rustfmt and Clippy. Bundled SQLite also needs a target C compiler. |
| GNU make, git, bash, coreutils | any recent | |
| Python 3 and optional Playwright | 1.63.0 (CI pin in `.github/workflows/ci.yml`) | Python runs release tests and generator checks. Playwright is for browser tests. Not 1.64.1 (the hc-qa-dev runner's version) yet: its WebKit reports and enforces `style-src-attr` violations for `<select>` elements that have no `style` attribute, so `tests/e2e/hcis-ui.mjs` fails "no CSP errors while applying custom theme" on WebKit only (found 2026-11-27; Chromium and Firefox are clean). |
| shellcheck 0.9.0, govulncheck v1.9.0 (optional) | — | Run in CI; skipped locally if missing. govulncheck v1.9.0 needs Go ≥ 1.26.0: `go install golang.org/x/vuln/cmd/govulncheck@v1.9.0`. |

For the default x86-64 Linux build and checks, CI uses Debian 13 (trixie) `musl-tools` and
`export CC_x86_64_unknown_linux_musl=musl-gcc`. See [BUILDING.md](../../BUILDING.md).
For local checks on x86-64 glibc with the matching Rust target and C compiler, use
`make check RUST_TARGET=x86_64-unknown-linux-gnu`. This does not validate the release target.

## Layout
```
CLAUDE.md                 agent instructions (paths point at docs/project/)
backend/                  Go module: cmd/hc-api (server), cmd/hc-broker (root broker), cmd/hlctl (CLI),
                          internal/{api,auth,audit,hostinfo,hwinfo,webui,guard,version,brokerclient},
                          internal/broker/{proto,types,ops,runner,server}
backend/audit-retention/  Rust worker for the SQLite API audit trail
frontend/app/             React + TypeScript + Vite UI shell
frontend/design-system/   CSS design tokens (theme seed)
sdk/theme/  sdk/plugin/   theme and declarative plugin development kits
schemas/openapi/          versioned API contract (v1)
packaging/                common systemd unit, Debian dev package, Fedora/openSUSE/Arch drafts
tests/                    integration (shell), e2e (Playwright), systemd (real-systemd smoke), packaging (install test), security, vm-fixtures
dev/                      disposable container script and libvirt VM harness (dev/vm)
docs/                     project spec, ADRs, audit, security, evidence, plans
scripts/                  security gate, reproducibility, license report, SBOM and notices
```

## Build and test
```bash
make build          # npm ci --ignore-scripts, vite build, embed UI, Go binaries and Rust worker in build/
make test           # Go, Rust, frontend and release tests
make lint           # gofmt, go vet, rustfmt, Clippy, tsc, eslint, prettier --check
make security       # guard tests, go vet, dependency policy, npm audit, notices/SBOM drift, reuse lint, secret scan
scripts/release-bundle.sh <ver> <dir>  # release DRY RUN: source archive, rebuild-from-archive check, packages, SHA256SUMS (publishes nothing; see BUILDING.md)
make check          # lint + test + security
make repro-check    # two clean builds of HEAD, compares SHA-256
make deb            # dev .deb in build/ (unsigned)
make rpm            # dev .rpm (Fedora/openSUSE) in build/ (unsigned)
make systemd-smoke  # package under real systemd in a disposable Ubuntu container (root, docker, debootstrap)
```

### Fedora development RPM installation

For a downloaded development RPM, use Fedora's native dependency-resolving installer:

```sh
sudo dnf install ./homelab-control-VERSION.x86_64.rpm
```

Replace `VERSION` with the version in the downloaded filename.

Phase 1 development packages are **unsigned** (ADR 0009). Verify the exact artifact's
CI provenance and published SHA-256 before installation; a checksum alone does not
establish who produced it. DNF's default local-file policy may skip OpenPGP checks
and print a warning: successful installation is not proof of an authenticated package.
An administrator may configure stricter local-package checks; respect failures rather
than overriding them. Do not use `--nogpgcheck`, `--nosignature` or trust-policy edits.

The disposable Fedora installation matrix uses this same local-file path. Other RPM
families retain their existing test path; this does not change release signing policy.

Run Go tests as a **non-root** user: one test checks permission handling and is skipped as root.

## Run locally (dev mode)
```bash
make build
mkdir -p .dev/etc && chmod 700 .dev
printf 'dev:x:1000:100::/home/dev:/bin/bash\n' > .dev/etc/passwd
printf 'sudo:x:27:dev\n' > .dev/etc/group
read -rs PW && printf '{"admins":{"dev":"%s"},"others":{}}\n' "$PW" > .dev/accounts.json; unset PW
python3 tests/integration/fake_broker.py .dev/broker.sock .dev/accounts.json &
build/hc-api -dev-insecure-http -listen 127.0.0.1:9180 \
  -broker-socket .dev/broker.sock -dev-etc-dir .dev/etc -state-db .dev/state.db
# open http://127.0.0.1:9180/ and sign in as dev
```
Sign-in uses system accounts checked by the root broker (ADR 0018). This example instead uses the
test-only stand-in broker, which answers only `auth.verify` from `.dev/accounts.json`;
`-dev-etc-dir` (loopback dev mode only) points the administrator re-check at the fixture files.
Pages that need the real broker report it unavailable. For broker testing use a disposable machine
and the [service management guide](../user/SERVICE-MANAGEMENT.md).

The state database (`-state-db`, M2 PR-1a) holds persistent sessions (SHA-256 of the cookie only) and
the API audit trail; its directory must be 0700 and owned by the user running `hc-api` (`.dev` above).
`-state-db=""` falls back to in-memory sessions and the `-audit-log` JSONL file. A signed-in
administrator holds every scope, including `audit.read` ([accounts](../../README.md#accounts)).
The broker host must run systemd with journald and have a `systemd-journal` group. Verify an audit log, with an optional
journal checkpoint (see `docs/security/AUDIT-LOG.md`):
```bash
build/hlctl audit verify --db .dev/state.db [--checkpoint SEQ:HASH]     # API audit trail
build/hlctl audit export --db .dev/state.db                               # JSON Lines
```

Frontend hot reload: run hc-api as above, then `cd frontend/app && npm run dev` and open
`http://127.0.0.1:5173/` (Vite proxies `/api` to 9180; the Origin check accepts the proxied host).

`-dev-insecure-http` is refused on non-loopback addresses. For LAN access use `-tls-cert/-tls-key`
or a local TLS reverse proxy with `-behind-tls-proxy -allowed-origins https://your-host`.

## Conventions
- Never add a route outside `Server.handle` (guard test enforces).
- Process execution only in `internal/broker/runner` (guard test enforces); `hc-api`/`hlctl` must never
  link `broker/runner`, `broker/ops` or `broker/server` (import-graph guard test).
- New broker operations require: a registry entry, a scope, typed args, tests, an update to
  `TestRegistryIsClosed`, the OpenAPI file, and security review (ADR 0008). Operations
  that take arguments also follow ADR 0008 Amendment 1 (strict decode, validation in both tiers,
  `AuditArgs` summary, fuzz test). Write operations follow ADR 0011 and ADR 0008 Amendment 2
  (plan/apply pair, plan tokens, locks, journal, `root-exec` templates); the step-by-step checklist
  is [`BROKER-WRITE-OPERATIONS.md`](BROKER-WRITE-OPERATIONS.md).
- Every API route must be in `schemas/openapi/homelab-control.v1.yaml` with its scope (contract test).
  Check both the wrapper and handler for CSRF checks, including audited GETs. Declare
  `session` and `csrf` together in one security requirement when both are required.
  Separate requirements allow either credential. Reference the shared `Origin` header
  for non-GET operations, including login. Quote descriptions containing commas in
  inline YAML mappings. Run `python3 -m unittest tests.release.test_openapi` with the
  existing CI PyYAML tooling alongside the Go route guard.
- UI: no inline styles/scripts (CSP), no raw HTML rendering (lint enforces), no fabricated values —
  show "Unknown"/"Unavailable" with the data source.

## Continuous integration
`.github/workflows/ci.yml` runs on every push to `main` and every pull request, and can be started by hand:
**Actions** tab → workflow **ci** → **Run workflow** → choose the branch → **Run workflow**. A manual run
takes no inputs and runs exactly the same jobs as push/PR CI: lint, tests,
security gate, reproducible build, packages and payload checks, install matrix, real-systemd tests, the upgrade
test from the published package, browser e2e, release dry run and reproducibility
comparison. It needs a branch that contains this trigger (on the default branch
it appears once merged). The token is read-only and nothing is published.

Ubuntu 26.04 hosts coordinate Actions. The CI build, release gate and both release builds use
`dev/disposable/build-trixie.sh` with a pinned Debian 13 image and read-only toolchains.
Run local builds and offline checks on Debian 13 by default. See the [target matrix](../project/07-DISTRO-PACKAGING.md).

Actions are official `actions/*` releases pinned by commit SHA (ADR 0006); update them by changing the SHA
and the tag comment together after reading the release notes. `release.yml` and `release-build.yml` must use
the same SHAs (`tests/release/test_workflow_policy.py` fails otherwise).

The release dry run (`release-dry-run`) calls the reusable `.github/workflows/release-build.yml`, the same
workflow the manual **release** workflow uses, with the exact toolchain in
`packaging/release/toolchain.env`. Changing a pin there is a reviewed change: the dry run on that PR shows
whether the new toolchain still reproduces. `make test-release` runs the release tooling unit tests, the
workflow policy tests (PyYAML needed; skipped locally without it) and the package version-ordering checks.
Releasing is documented in `docs/release/RELEASING.md`.
