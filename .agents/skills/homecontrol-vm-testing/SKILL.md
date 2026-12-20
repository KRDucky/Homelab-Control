---
name: homecontrol-vm-testing
description: "Plan or run HomeControl disposable VM acceptance tests, packaging and real end-to-end validation."
---

<!-- SPDX-FileCopyrightText: 2026 The Homelab Control Authors -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# HomeControl vm-testing

Read root AGENTS.md and applicable project docs first. Follow recorded owner authorization and current source; these instructions do not authorize new privileges, host changes, merges or releases.

Read docs/project/08-TESTING-AND-ACCEPTANCE.md before testing. Use only explicitly designated disposable guests and virtual resources; confirm identities before any mutation. Never run mutating tests on MediaMouse/OpenBot, tank or real host disks. Install actual artifact; record source SHA, artifact hash, distro/version, tool versions, isolation, commands, UI/API observations, pass/fail counts and sanitized evidence. Test negative paths and interrupted/recovery behavior when applicable. Debian/Ubuntu supported matrix first; check latest owner policy. Do not delete retained guests/disks without authorization. CI/mocks/containers do not replace installed guest proof. Unrun or failed tests are unverified. Apply Graphify gate.

Report work performed, checks actually run, findings, blockers and next action. Do not claim acceptance or production readiness without the recorded gates.
