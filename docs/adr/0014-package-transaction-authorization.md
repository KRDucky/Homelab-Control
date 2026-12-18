<!-- SPDX-FileCopyrightText: 2026 The Homelab Control Authors -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# ADR-0014: Package transaction authorization (M4 proposal)

**Status: Proposed — NOT accepted; no package writes authorized.**
**Date:** 2026-11-23
**Related:** ADR 0001, 0006, 0008, 0011, proposed package-source trust ADR 0015, `docs/project/04-ROADMAP.md`, issue #91.

## Context and boundary

The M4-1a parsers and M4-1b Software Center provide cache-oriented reads. They do not resolve, approve or execute package transactions. The read-only source flags are heuristics, not cryptographic verification. This ADR proposes the narrowly reviewed write path necessary for M4; it is a design checkpoint, not permission to implement or run it on any host.

The core broker exclusively owns process execution and mutation; Extensions may supply pure parsing and presentation but may not choose commands, privileges, paths, sources or grants. Unknown distro/tool versions fail closed.

## Product model: APT web frontend, not another resolver

The initial Debian/Ubuntu Software Center is a graphical front end to **APT**. Search and selection should feel like Synaptic/Aptitude: browse names, descriptions, installed/available versions, origins, upgrade state, and a queue of marked actions. APT remains responsible for the authoritative dependency calculation, conflicts, maintainer scripts, package downloads, unpack/configure and dpkg state. HomeControl does **not** implement its own dependency-solving algorithm.

Use reviewed APT/dpkg interfaces by task: `apt-cache search/show/policy` and `dpkg-query` for browse/details/installed, apt's cached upgrade metadata for update previews; `apt-get -s` to generate a proposed transaction; fixed `apt-get install/remove/purge/upgrade` templates (and a separately approved `apt-get update` flow) for application. The exact per-version argv and behavior must be verified before use. Non-interactive execution must make conffile questions, debconf prompts and lock contention explicit rather than silently choosing unsafe defaults. The UI shows APT's own proposed dependency additions, removals, upgrades and downgrades and requires explicit confirmation.

A simulation is **not** a transaction lock or guarantee: fresh metadata, installed state, pin priorities, repositories and APT resolver decisions may change before apply. Existing broker plan tokens, digest/revalidation, approved source trust and durable transaction journal still apply. If the actual transaction cannot be constrained to the reviewed plan, refuse rather than claim the simulation enforces exact outcomes. No shell, generic CLI, homegrown package database or new dependency graph engine.

## Native package manager policy (owner direction 2026-11-23)

HomeControl integrates each distro's native package tooling rather than introducing **PackageKit** as a shared backend. For the first stable release, use APT and dpkg directly on Debian and Ubuntu. A single Software Center user experience may normalize read-only presentation and transaction summaries, but the package manager remains the sole authority for resolution and execution. Do not build or depend on a PackageKit compatibility layer.

After the Debian/Ubuntu `.deb` release is stable and fully functioning, future separately reviewed integrations may use **DNF** for Fedora/RPM-family distributions and **Pacman** for Arch. **Paru** is an optional future Arch/AUR integration, not interchangeable with Pacman and not assumed installed; AUR packages execute third-party build scripts and therefore need a distinct trust and execution policy and explicit approval. openSUSE's native tooling needs separate evaluation rather than assuming DNF covers all RPM distributions. None of these deferred integrations expands M4's initial write target.

## Proposed decision — separately authorize before implementation

* Add explicit `packages.manage` (known, never default, never implied by `packages.read` or admin-facing UI). Gate API and broker independently. Leave existing GET semantics unchanged.
* A package transaction has **two distinct phases**, `packages.transaction.plan` (non-mutating) and `packages.transaction.apply` (privileged). No generic argv, shell, install script, arbitrary repo URL, arbitrary package file path or arbitrary action.
* First proposed action set, if accepted: install a named package from an already configured, trusted source; remove a named package; upgrade explicitly selected packages. Full-upgrade and repository/key mutations are separate decisions. Package identity uses verified distro/family plus strict package-name grammar and a canonical package identity returned by the resolver; reject option-looking names, path separators, control characters, unexpected aliases and ambiguous matches.
* Plan derives proposed installs, upgrades, removals, downgrades, versions, architectures, selected source, dependency additions, reverse-dependency removals, disk impact and scripts/hooks risk from the actual distro resolver. Never present a guessed dependency graph. If the resolver cannot reliably supply a complete preview, refuse.
* **Release sequencing (owner direction 2026-11-23): Debian/Ubuntu only.** Establish a stable, fully functioning .deb release before beginning RPM (Fedora/openSUSE) or Pacman (Arch) distribution support. The first package-write slice is limited to reviewed Debian/Ubuntu releases; do not interpret existing multi-family read parsers as authorization to implement writes for other families. Validate each supported Debian/Ubuntu release separately with exact command templates and disposable-VM evidence.
* Treat maintainer scripts, triggers and package-manager hooks as **arbitrary privileged code from the trusted package publisher**. A closed argv template does not remove that risk. Repositories not passing ADR 0015 cannot be selected.
* Plan must neither refresh metadata nor silently download packages; any refresh/download behavior requires separate, conspicuous approval and a documented networking boundary. A plan records metadata snapshot, candidate versions and source identity; do not silently substitute a newer candidate.
* Use existing ADR 0011 broker-minted single-use plan tokens (120-second expiry, actor+session+op binding), mandatory password step-up (all package actions classified disruptive), host-wide `packages` lock, durable fsync'ed intent before execution, durable outcome after, and explicit uncertain/interrupted statuses. No automatic retry or blanket rollback claim.
* At apply, re-read installed state, resolver output, repository trust/config and cache metadata under the broker's trusted execution context; compare a canonical digest of the complete plan, and reject any difference as conflict. Recheck scopes and token binding. Prevent concurrent metadata or source mutation from bypassing this check; where package-manager locking cannot guarantee it, fail closed.
* Exact executable path, argv, environment, cwd, stdin, network policy, timeouts, output limits, exit-status handling and package-manager locks belong in reviewed runner templates. No user-supplied flags. Never let an API/client-provided package name become a command option.
* Audit plan requests/refusals and apply intents/outcomes without package-list secrets or tokens; expose only reviewed summaries. The broker journal is authoritative when the client disconnects. Surface failures and reboot requirements honestly.
* No write controls in the current Software UI until this ADR and ADR 0015 are owner accepted and the VM acceptance gate has passed. Keep host installations (including MediaMouse/OpenBot) out of development verification.

## Code review workflow

Before each component change, cross-check current GitHub code with Graphify's indexed call/dependency graph: API handlers and auth/audit, broker operation registry, runner templates, package parser, frontend integration and affected tests. Check the Graphify indexed commit against the current branch and use direct source inspection if stale, ambiguous or absent. Graphify is supplemental review evidence, never a substitute for runnable tests, security review or distro VM verification. The 2026-11-23 inspection of core `backend/internal/api/packages.go` and `backend/internal/broker/ops/packages.go` found existing audited GET handlers, broker calls, closed query mapping and parser dependencies. No write path was reviewed or validated by that inspection.

## Acceptance and test plan (not executed)

1. Unit/negative tests: unsupported distro or version, no trusted source, unsigned/ambiguous candidate, unexpected dependencies, option injection, path/Unicode spoofing, stale cache, changed repository keys/config, tampered resolver output, excess dependency graph, insufficient disk, script/hook disclosure, wrong actor/session/scope, token replay/expiry, missing step-up and failed journal.
2. Contract tests: OpenAPI, scopes, audit-before-release and broker op/runner allowlist snapshots; no new executable imports in `hc-api` or Extensions; tamper tests for the compiled Extensions import boundary.
3. Disposable isolated VM matrix for each enabled distro/version: dependency installs, safe removals, upgrades, cancellation/interruption, reboot, lock contention, stale plan, repository/signing failures, audit and restart recovery. Inspect installed packages before and after; capture package-manager logs and broker journal. Tests must not touch host disks or production services.
4. Packaging and security checks on the built artifact, including installation and upgrades on supported release images. CI success alone is not owner acceptance.
5. Owner reviews command templates, observed resolver semantics, source-trust evidence, deviations and remaining risks **before** the write code is enabled; publish exact supported distro/version list and explicitly unsupported cases.

## Alternatives and unresolved choices

* Keep Software Center read-only indefinitely: safest, but does not satisfy M4.
* Delegate to arbitrary package-manager CLI via API: rejected; violates broker boundary.
* PackageKit or distro-native transaction APIs: revisit per distro only after reviewing privilege, preview fidelity and supply chain; do not substitute silently.

**Open for owner decision:** first write-enabled Debian/Ubuntu version(s), whether removal and upgrade belong in the first slice, metadata refresh UX, script/hook risk presentation, resource limits and VM acceptance matrix. This ADR intentionally makes no production authorization.

## Amendment 1 (2026-12-18, M12-2a, owner-authorized for implementation and isolated testing): Docker packages

The owner decided on 2026-12-18 that Docker's apt repository is the primary source for Docker (ADR 0017 item 9)
and authorized M12-2a implementation and isolated testing. This is the first package write and it is narrow:

- **Packages:** only `docker-ce`, `docker-ce-cli`, `containerd.io`, `docker-buildx-plugin`,
  `docker-compose-plugin` from Docker's repository, or the fallback `docker.io` plus the distribution's
  Compose v2 package (`docker-compose` on Debian, `docker-compose-v2` on Ubuntu). No other package can be
  named. Scope `docker.install` (known, never default); `packages.manage` stays unbuilt.
- **Plan:** APT's own simulation, first with the bare names, then with the exact `name=version` targets it
  chose. Each candidate's origin is checked with `apt-cache policy` (Docker's packages must come from
  `https://download.docker.com/linux/<id> <codename>/stable`; the fallback must not come from Docker's host).
  Removals are allowed only for the distribution's Docker packages (`docker.io`, `docker-doc`,
  `docker-compose`, `docker-compose-v2`, `podman-docker`, `containerd`, `runc`, `docker-cli`,
  `docker-buildx`) and then need the typed confirmation `switch to docker-ce`; any other removal, and any
  downgrade, refuses the plan. The plan says the daemon restarts, that `/var/lib/docker` is kept and that there
  is no rollback.
- **Refresh:** `apt-get update` is its own planned and confirmed step (the source step), shown before it runs.
  The package plan never refreshes or downloads.
- **Apply:** token, step-up and lock as in ADR 0011; the simulation is run again with the same targets and must
  give the same changes; then `apt-get install` with the pinned targets through the closed template, then
  `dpkg` status and `docker.service` state are read back. A failed or timed-out install is reported, never
  retried.

Everything else in this ADR (general package install, remove and upgrade) remains Proposed and unauthorized.
