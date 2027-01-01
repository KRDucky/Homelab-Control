# Building Homelab Control from a release source archive

Use Debian 13 (trixie) by default. The hosted Ubuntu 26.04 runners supply the pinned tools.
CI and both independent release builds run as a non-root user inside the pinned Debian image
in `dev/disposable/build-trixie.sh`. The container is a build aid only.

Each release publishes `homelab-control-<version>-source.tar.gz`: the **complete corresponding source**
of the binaries and packages in that release. It contains:

- the repository at the release commit (`git archive`), including build scripts, packaging, tests and
  documentation;
- `vendor-sources/npm/`: the published npm tarballs of every package compiled into the web UI bundle
  that `hc-api` embeds (React, React DOM, scheduler, Inter and JetBrains Mono fonts), each checked against the sha512
  integrity in `frontend/app/package-lock.json` (`MANIFEST.txt`);
- `vendor-sources/go/download/`: from 0.2 on, the Go module files (`.zip`, `.mod`, `.info`) of every
  third-party Go module the binaries are built from (the reviewed list in `backend/go-deps-allowlist.json`;
  ADR 0006 amendment 1), in Go module proxy layout. `backend/go.sum` verifies each one;
- `vendor-sources/cargo/`: the source of every Rust crate in `backend/audit-retention/Cargo.lock`
  (`cargo vendor --versioned-dirs`; reviewed list `backend/audit-retention/rust-deps-allowlist.json`,
  ADR 0006 amendment 4), each checksummed by cargo, for `hc-audit-retention`;
- `RELEASE-BUILDINFO`: version, commit, `SOURCE_DATE_EPOCH` and the exact Go, Node.js, npm and Rust
  versions used for the published binaries.

It contains the complete committed tree; nothing is omitted.

## Requirements
- Go, Node.js/npm and Rust at the versions in `RELEASE-BUILDINFO` (other versions build, but produce
  different bytes). Go comes from <https://go.dev/dl/>; verify the download checksum. Rust: `rustup
  toolchain install <rust> --profile minimal -t x86_64-unknown-linux-musl` (`backend/audit-retention/rust-toolchain.toml`
  selects it), plus a musl C compiler for the bundled SQLite (`musl-tools`; `CC_x86_64_unknown_linux_musl=musl-gcc`).
- GNU make, bash, coreutils, tar, gzip; `dpkg-deb` for the `.deb`. `rpmbuild` is only for the
  Fedora script, which this release does not run.
- Network access to the npm registry for `npm ci`, which installs the build tools pinned in
  `frontend/app/package-lock.json` (Vite, TypeScript, …) and checks each against its recorded integrity.
  These are general-purpose build tools that are not part of the program.

## Build
```bash
tar -xzf homelab-control-<version>-source.tar.gz
cd homelab-control-<version>
grep -E '^(go|node|npm|rust|build_command)=' RELEASE-BUILDINFO
# Go modules come from the archive, offline (0.2 and later); go.sum still checks every module:
export GOPROXY="file://$PWD/vendor-sources/go/download" GOFLAGS=-mod=readonly GOSUMDB=off GOTOOLCHAIN=local
# Rust crates come from the archive, offline; cargo checks each crate's checksum:
printf '[source.crates-io]\nreplace-with = "vendored"\n[source.vendored]\ndirectory = "%s/vendor-sources/cargo"\n' "$PWD" > /tmp/cargo-offline.toml
make build VERSION=<version> SOURCE_DATE_EPOCH=<source_date_epoch from RELEASE-BUILDINFO> \
  CARGO="cargo --offline --config /tmp/cargo-offline.toml"
packaging/debian/build-deb.sh <version>      # the release package: .deb
# Not part of the first release (scripts remain for later):
# packaging/fedora/build-rpm.sh <version>
# packaging/arch/build-pkg.sh <version>      # Arch Linux, as a normal user
```
Run the packaging commands with the same `SOURCE_DATE_EPOCH` exported; package timestamps come from it.
`make build` runs `npm ci --ignore-scripts`, builds the UI, embeds it and builds `build/hc-api`,
`build/hlctl`, `build/hc-broker`, the static `build/hc-audit-retention`, `build/hc-storage-probe`, `build/hc-mergerfs-apply`, and `build/hc-apt-apply`. Version and timestamps come
from the command line, not from Git.

## Verify
```bash
cd build && sha256sum hc-api hlctl hc-broker hc-audit-retention hc-storage-probe hc-mergerfs-apply hc-apt-apply *.deb
# compare with the binaries in homelab-control-<version>-linux-<arch>.tar.gz and the release SHA256SUMS
```
For a prerelease such as `0.1.0-dev.1`, the `.deb` you build is named `homelab-control_0.1.0~dev.1_amd64.deb`
(Debian version `0.1.0~dev.1`, which sorts before `0.1.0`); the release publishes the same bytes as
`homelab-control_0.1.0-dev.1_amd64.deb`, because GitHub may rename asset names containing `~`.
The exact toolchain of every release is pinned in `packaging/release/toolchain.env` and recorded in
`RELEASE-BUILDINFO`.

Build the `.rpm` on a machine where Homelab Control is **not installed**: `rpmbuild` stores the numeric
group ID of the `homelab-control` group in the package when that group exists on the build host, so the
bytes then differ (the installed files and ownership by name are the same). Verified 2026-10-21 for
v0.1.0-dev.1: an independent rebuild outside GitHub gave byte-identical binaries and `.deb`, and an
identical `.rpm` once the build host had no `homelab-control` group.
**Historical reproduction results** (before the Debian 13 change): binaries and the `.deb` built from
the source archive alone are byte-identical to those built from Git at the same commit, and all release
files are identical across two complete runs on independent GitHub `ubuntu-24.04` runners.
**What has not**: identical output with a different Go or Node.js patch version, on other distributions,
or by an independent third party. Use exactly the toolchain listed in `RELEASE-BUILDINFO`.
An earlier prerelease also compared an `.rpm` and an Arch package. Those packages are not in this release.
The `.rpm` note above (build host must not already have the `homelab-control` group) still applies if you
run `packaging/fedora/build-rpm.sh` yourself.

## Licences
`LICENSE.md` (GPL-3.0-or-later), `NOTICE.md` (including the MIT-licensed parts), `REUSE.toml` (per-file
boundaries) and `docs/compliance/THIRD-PARTY-NOTICES.md`.
