<!-- SPDX-FileCopyrightText: 2026 The Homelab Control Authors -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# ADR-0017: Compose manager, Docker endpoints and container app catalog (M12)

**Status: Proposed — NOT accepted.** Product direction decided by the owner 2026-12-18
([`../m2/OWNER-DECISIONS.md`](../m2/OWNER-DECISIONS.md)); this ADR proposes how to build it.
**Date:** 2026-12-18
**Implementation:** M12-1 (read-only views and the onboarding detect step) is implemented on branch
`feat/m12-1-docker-readonly` and awaits owner acceptance; see [`../m12/M12-1-READ-ONLY-DOCKER.md`](../m12/M12-1-READ-ONLY-DOCKER.md)
and ADR 0008 Amendment 22 (Proposed). M12-2 part 2 (Compose lifecycle for HomeControl-owned and adopted
projects, adoption, the YAML/`.env` editor API) was merged in #218 for
isolated testing (owner 2026-12-18); see [`../m12/M12-2-COMPOSE-LIFECYCLE.md`](../m12/M12-2-COMPOSE-LIFECYCLE.md)
and ADR 0008 Amendment 23 (Proposed). Item 1's "own reviewed helper" is `hc-docker-compose`.

M12-2 part 1 (onboarding apply and presets, directory picker,
chown/chmod and Tools → Fix permissions through the opt-in `hc-files-perms` helper; ADR 0008 Amendment 24,
Proposed) is implemented on branch `feat/m12-2-onboarding-permissions` for isolated testing and awaits owner
acceptance; see [`../evidence/m12/M12-2-ONBOARDING-PERMISSIONS.md`](../evidence/m12/M12-2-ONBOARDING-PERMISSIONS.md).
**Related:** ADR 0001, 0006, 0008, 0011, 0015; design [`../m12/APP-STORE-AND-COMPOSE-MANAGER.md`](../m12/APP-STORE-AND-COMPOSE-MANAGER.md).
**Replaces:** the 2026-11-12 "defer to Arcane/Dockhand" rule in `docs/project/05-FEATURE-CATALOG.md` and
`docs/m2/CAPABILITY-MATRIX.md`.

## Context

HomeControl can list rootless Compose services through `hc-docker-metadata` and can patch Traefik labels in an
allowlisted file. It cannot run Compose, manage networks or install apps. The owner decided HomeControl is the
Docker manager (other managers may coexist), rootful by default with an optional rootless setup, with an app
store built from curated, imported and linked third-party sources.

## Decision (proposed)

1. **Broker-only Docker access.** A new broker op family `docker.*` is the only way to Docker. Reads (M12-1) go
   through the opt-in `hc-docker-probe` helper, the only process that opens a Docker socket (ADR 0008
   Amendment 22); write ops get their own reviewed helper or runner class in M12-2. `hc-api` never joins the
   `docker` group. Engine API calls use stdlib `net/http` over a Unix socket with a
   fixed path allowlist per op; Compose uses closed `docker compose` argv templates with a validated project
   directory, `--project-name` and file list. No op forwards a caller-supplied API path, flag or argument.
2. **Endpoints.** The rootful endpoint (`/var/run/docker.sock`) is the default. Rootless endpoints are added per
   user by a guided setup op and use `/run/user/<uid>/docker.sock`. Endpoints come from root-owned
   configuration, never from a request.
3. **Ownership and adoption.** Writes are allowed only on projects whose owner is `homecontrol` (created under the
   stacks root or adopted). Adoption records path, file set and SHA-256 hashes; any later external change blocks
   writes until re-adoption. HomeControl never moves or rewrites another manager's files during adoption.
4. **Write authorization.** Every write is an ADR 0011 plan → confirm → execute op with audit, per-project lock
   and stale-plan detection. Destructive plans (volume deletion, prune, remove of running containers, network
   removal with attachments) list exactly what is lost and require a typed confirmation. Scopes: `docker.read`,
   `docker.operate` (lifecycle), `docker.configure` (edit, networks, adopt, install), `docker.destroy`
   (volume deletion, prune). None is granted to existing accounts automatically.
5. **Compose parsing.** HomeControl writes YAML for its own templates from structured data. To read existing
   projects it uses `docker compose config --format json` run by the broker (and `--quiet` for validation, so
   interpolated secrets are not printed). No YAML module is added to Go (ADR 0006 unchanged).
6. **Catalog.** A normalized, JSON-only catalog index (`schemas/catalog/v1.json`) is built by a CI job from the
   sources in `catalog/sources.json`, reviewed as a pull request, and published signed. Hosts download and verify
   it with an unprivileged timer; they never fetch third-party sources for the shared index. Import requires a
   recorded license that permits redistribution; otherwise the source is `linked` only.
7. **Install safety.** Catalog entries are untrusted data. Risk findings (privileged, host PID, Docker socket,
   sensitive bind mounts, `SYS_ADMIN`/`NET_ADMIN`, host network, devices, unpinned tags) are flagged in the index
   and blocked or acknowledged in the wizard. Images are pinned to a digest at install. Nothing installs from a
   sync; only an operator-confirmed wizard plan runs `pull` and `up -d`.
8. **Presets.** Host-wide reusable values (identity profile, timezone, appdata and data roots, network, proxy,
   restart policy) live in the state database. Template variables are matched to presets by platform variable,
   variable name, container path and declared image convention, each with a confidence; only exact matches are
   filled without confirmation. Secrets are never presets. Changing a preset never rewrites installed projects.
   Presets are defined in a first-run **Docker onboarding** plan (endpoint, compose file storage `stacksRoot`,
   container config storage `appdataRoot`, data roots, identity, timezone, proxy network). It never creates users or
   groups and never installs packages.
   **Ownership and permissions** (owner 2026-12-18): HomeControl runs `chown`/`chmod` as a general file manager
   ADR 0011 write (`files.permissions.plan/apply`, scope `files.write`; Docker flows may run it with
   `docker.configure` on Docker storage) on any path inside the file manager's configured roots;
   `--no-dereference --preserve-root`, recursive only when planned, mount points not crossed without
   acknowledgement, scan-first plan with counts, cancellable job, partial results reported (no rollback claimed).
   Media-family apps (a reviewed table: *arr managers, download clients, media servers) use one uniform mount,
   `<dataRoot>` → `/data`, with a standard `torrents`/`usenet`/`media` tree, so paths match across containers and
   hardlinks work. Container paths are rewritten only for families in that table, each covered by a VM test.
9. **Installing Docker** (owner 2026-12-18: "add the docker apt repo as the primary source"). Docker's apt
   repository (`download.docker.com`, component `stable`, key `9DC858229FC7DD38854AE2D88D81803C0EBFCD88` shipped in
   the package and pinned) is the primary source for `docker-ce`, `docker-ce-cli`, `containerd.io`,
   `docker-buildx-plugin`, `docker-compose-plugin` and `docker-ce-rootless-extras`; distribution packages are the
   fallback. Written as one deb822 source with `Signed-By:` its own keyring, under ADR 0014 transaction rules; it is
   the first source enrolled under ADR 0015 and authorizes no other repository or package. Rootless setup uses
   `docker-ce-rootless-extras` from it; never `curl | sh`.
10. **GPUs** (owner 2026-12-18). Read-only GPU detection; install plans for NVIDIA drivers from the distribution
    archive and the NVIDIA Container Toolkit from NVIDIA's repository (key `C95B321B61E88C1809C4F759DDCAE044F796ECB0`,
    shipped and pinned, `stable` only), with `nvidia-ctk` merging `daemon.json`; AMD and Intel use in-kernel drivers
    plus distribution firmware and need no vendor repository. Templates declare GPU use; the wizard maps a chosen
    device to Compose (`deploy...devices` for NVIDIA, `/dev/dri`/`/dev/kfd` plus `render`/`video` GIDs for AMD and
    Intel). Reboots are offered, never automatic; unsigned modules under Secure Boot are refused.

## Consequences

- Rootful socket access through the broker is root-equivalent; the op list and its tests are the security
  boundary. The existing rootless-only constraint stays for `hc-docker-metadata`.
- The guard tests in `backend/internal/guard` must cover the new ops (only `broker/runner` executes programs).
  M12-2 adds one reviewed exemption: `internal/composeexec` (the `hc-docker-compose` helper) runs only its closed
  `docker compose` grammar, pinned by `TestDockerComposeHelperConfined`.
- The catalog build tool runs only in CI. Python's standard library has no YAML parser, so the tool needs one pinned,
  hash-checked YAML package in its CI environment; it is never installed on hosts or linked into Go binaries.
- The catalog pipeline adds a CI workflow and a signing key; release signing (ADR 0009) is a prerequisite for
  trusted index signatures. Until then the index is checksum-verified and marked unsigned.

## Verification gates (not executed)

Debian 13 and Ubuntu 26.04 disposable VMs, installed package: read views on rootful and rootless endpoints;
lifecycle and refusal paths (foreign owner, hash drift, `down -v` without confirmation, stale plan); network
create/connect/remove; catalog index signature and schema rejection; wizard installs of a curated and an imported
app with port conflict and risk acknowledgement paths.

## Open decisions

Signing key custody for the catalog index; which imported sources are enabled first after license review.
