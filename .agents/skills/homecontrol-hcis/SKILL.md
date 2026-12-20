---
name: homecontrol-hcis
description: "Implement or review React/TypeScript UI, HCIS components, accessibility and Docker UI handoff."
---

<!-- SPDX-FileCopyrightText: 2026 The Homelab Control Authors -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# HomeControl hcis

Read root AGENTS.md and applicable project docs first. Follow recorded owner authorization and current source; these instructions do not authorize new privileges, host changes, merges or releases.

Read docs/ui/hcis and relevant UI handoff (especially docs/m12/UI-HANDOFF.md). Match actual OpenAPI types, routes, module capability and scope, and use existing HCIS components/tokens. Respect owner-directed separate UI work; avoid unrequested design changes. Show loading, empty, unavailable, forbidden, error and truncated states truthfully. Do not fabricate data or enable controls for unimplemented functionality. Use keyboard-accessible semantic UI, responsive layouts and focus/error handling. Verify typecheck, lint, frontend tests, Playwright and accessibility on relevant fixtures and installed guests when claiming full functionality.

Report work performed, checks actually run, findings, blockers and next action. Do not claim acceptance or production readiness without the recorded gates.
