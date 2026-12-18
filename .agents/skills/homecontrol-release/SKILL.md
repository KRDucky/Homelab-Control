---
name: homecontrol-release
description: "Prepare or review Debian packaging, toolchain pins, SBOM, signing or release verification."
---

<!-- SPDX-FileCopyrightText: 2026 The Homelab Control Authors -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# HomeControl release

Read root AGENTS.md and applicable project docs first. Follow recorded owner authorization and current source; these instructions do not authorize new privileges, host changes, merges or releases.

Read packaging/release docs, current supported distro policy and ADR 0009. Preserve reproducible builds, exact toolchain/dependency pins, native .deb packaging and hardened units. Keep newly privileged helpers opt-in unless separately approved. Regenerate reviewed SBOM and third-party notices for dependency changes. Verify install, upgrade, rollback/uninstall and artifact identity on supported disposable guests. Distinguish unsigned prerelease, draft release, merged code and production-ready release. Do not publish, sign or activate a release without explicit owner authorization; report missing evidence.

Report work performed, checks actually run, findings, blockers and next action. Do not claim acceptance or production readiness without the recorded gates.
