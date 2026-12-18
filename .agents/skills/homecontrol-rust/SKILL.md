---
name: homecontrol-rust
description: "Implement or review Rust helpers, dependency changes, SQLite retention, and Cargo tests."
---

<!-- SPDX-FileCopyrightText: 2026 The Homelab Control Authors -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# HomeControl rust

Read root AGENTS.md and applicable project docs first. Follow recorded owner authorization and current source; these instructions do not authorize new privileges, host changes, merges or releases.

Read current Rust helper code, dependency/license allowlist and audit retention design. Use existing approved crates and exact lockfile; no new dependency without license, security and owner review. Preserve bounded work, archive verification before pruning, failure recovery and secret-safe logging. Avoid unsafe code unless explicitly justified and reviewed. Run cargo test --locked, repository Rust dependency/security checks and SBOM/notice checks when dependencies change. Verify the pinned toolchain; record limitations rather than suppress findings.

Report work performed, checks actually run, findings, blockers and next action. Do not claim acceptance or production readiness without the recorded gates.
