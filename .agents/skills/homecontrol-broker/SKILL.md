---
name: homecontrol-broker
description: "Design or change privileged broker operations, typed helpers, scoped plan/apply, locks and audit."
---

<!-- SPDX-FileCopyrightText: 2026 The Homelab Control Authors -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# HomeControl broker

Read root AGENTS.md and applicable project docs first. Follow recorded owner authorization and current source; these instructions do not authorize new privileges, host changes, merges or releases.

Read ADRs 0001, 0008 and 0011, existing guards and owner decisions. Require operation-specific authorization before implementing writes. Use closed typed verbs, peer authentication, least capabilities, opt-in helpers and no arbitrary shell or command passthrough. Keep API, broker and helpers separated according to current accepted or proposed ADRs; do not treat a proposal as approval. Bind plans to target identity and relevant state, expire/single-use tokens, revalidate at apply, lock, step-up where required, journal and independently verify. Refuse stale, unauthorized or ambiguous operations. Test confinement, malformed requests, races, cancellation, errors and audit redaction.

Report work performed, checks actually run, findings, blockers and next action. Do not claim acceptance or production readiness without the recorded gates.
