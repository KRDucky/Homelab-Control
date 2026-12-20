---
name: homecontrol-networking
description: "Work on ports, bonds/LACP, firewall or multi-provider reverse proxy management."
---

<!-- SPDX-FileCopyrightText: 2026 The Homelab Control Authors -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# HomeControl networking

Read root AGENTS.md and applicable project docs first. Follow recorded owner authorization and current source; these instructions do not authorize new privileges, host changes, merges or releases.

Read M10/M11 docs and relevant issues. Detect actual proxy product, execution environment, ownership and active firewall backend; never silently choose another stack. Use provider-specific APIs or confined config editing with validation, backups, explicit scoped plan/apply and verified reload. Protect management access with rollback or independently verified safe recovery; do not invent a generic rollback guarantee. Preserve unmanaged Compose files; review current override strategy and concurrent M12 ownership policy. Test unauthorized, invalid config, failure and recovery paths on isolated guests. Never change production routing or firewall without separate explicit approval.

Report work performed, checks actually run, findings, blockers and next action. Do not claim acceptance or production readiness without the recorded gates.
