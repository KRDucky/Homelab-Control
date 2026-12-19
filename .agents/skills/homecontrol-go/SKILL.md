---
name: homecontrol-go
description: "Implement or review Go services, API routes, broker clients, and Go tests in HomeControl."
---

<!-- SPDX-FileCopyrightText: 2026 The Homelab Control Authors -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# HomeControl go

Read root AGENTS.md and applicable project docs first. Follow recorded owner authorization and current source; these instructions do not authorize new privileges, host changes, merges or releases.

Read the architecture, ADR 0006 and guard tests. Keep Go standard-library-only unless the owner approves an ADR change. Follow existing route registration through Server.handle, scope declarations, CSRF/Origin/session checks, access audit, and matching OpenAPI contracts. Keep hc-api unprivileged; never import privileged internals or add process execution outside reviewed allowlists. Use bounded parsing, cancellation/timeouts, explicit errors and injectable fixtures. Test malformed inputs, authorization, concurrency and error paths. Run relevant Go tests as a non-root user and make check; follow the review skill.

Report work performed, checks actually run, findings, blockers and next action. Do not claim acceptance or production readiness without the recorded gates.
