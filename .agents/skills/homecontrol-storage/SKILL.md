---
name: homecontrol-storage
description: "Implement disk identity, storage planner, filesystems, RAID, MergerFS or SnapRAID management."
---

<!-- SPDX-FileCopyrightText: 2026 The Homelab Control Authors -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# HomeControl storage

Read root AGENTS.md and applicable project docs first. Follow recorded owner authorization and current source; these instructions do not authorize new privileges, host changes, merges or releases.

Read M5–M9 docs, shared storage engine and current owner gates. Use WWN/serial/by-id/UUID and topology, never volatile sdX as persistent identity. Show confidence and provenance; distinguish unknown from verified bays. Prefer standard distro tools within approved typed helpers. Respect shared claims, mount/ownership checks, fresh plan/device binding and destructive confirmations; do not bypass BlockNoExecute or claim rollback for non-atomic disk changes. Respect backend-specific rules such as XFS grow-only and offline repair. Test solely in disposable guests with virtual disks; never touch production tank, host md arrays or real disks. Record negative cases and actual post-operation state.

Report work performed, checks actually run, findings, blockers and next action. Do not claim acceptance or production readiness without the recorded gates.
