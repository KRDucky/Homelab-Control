---
name: homecontrol-docker
description: "Work on Docker Engine and Compose lifecycle, onboarding, adoption, networking, presets or app catalog."
---

<!-- SPDX-FileCopyrightText: 2026 The Homelab Control Authors -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# HomeControl docker

Read root AGENTS.md and applicable project docs first. Follow recorded owner authorization and current source; these instructions do not authorize new privileges, host changes, merges or releases.

Read docs/m12 and ADR 0017, then compare default branch and relevant open PRs. Use read-only inventory before writes; distinguish rootful/rootless endpoints and ownership evidence. Keep hc-api away from Docker sockets and enforce the typed helper boundary. Never mutate another manager's project without explicit adoption and unchanged evidence. Preserve YAML/ENV ownership/modes, validate candidates, use atomic saves and backups, keep secrets out of logs/argv/URLs, and gate volume destruction separately. Use official Docker APT repository per owner policy, distribution fallback with approved provenance. Prefer reviewed templates and consistent /data paths; never assume LSIO entrypoint/init overrides are safe. Test both Docker sources and endpoint modes on disposable supported guests; do not enable unaccepted controls.

Report work performed, checks actually run, findings, blockers and next action. Do not claim acceptance or production readiness without the recorded gates.
