---
name: homecontrol-security
description: "Review HomeControl authentication, authorization, confinement, secrets and security-sensitive changes."
---

<!-- SPDX-FileCopyrightText: 2026 The Homelab Control Authors -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# HomeControl security

Read root AGENTS.md and applicable project docs first. Follow recorded owner authorization and current source; these instructions do not authorize new privileges, host changes, merges or releases.

Read threat model, security docs, ADRs and current source. Trace each external input through session, scope, CSRF/Origin, validation, helper auth, command grammar, state binding and audit. Assess path traversal/symlink races, secret leakage, privilege expansion, injection, stale plans, protected targets and malicious config. Use existing project guards and appropriate security tools; validate findings with evidence, not exploit live systems. Keep dependency checks, SBOMs and notices current. Fix confirmed actionable issues, add negative regressions, retest and report remaining gaps. Security tooling never authorizes production access or replaces owner acceptance.

Report work performed, checks actually run, findings, blockers and next action. Do not claim acceptance or production readiness without the recorded gates.
