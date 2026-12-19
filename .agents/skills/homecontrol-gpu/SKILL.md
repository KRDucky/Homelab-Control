---
name: homecontrol-gpu
description: "Design GPU discovery, driver installation, container runtime integration or GPU-aware Compose."
---

<!-- SPDX-FileCopyrightText: 2026 The Homelab Control Authors -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# HomeControl gpu

Read root AGENTS.md and applicable project docs first. Follow recorded owner authorization and current source; these instructions do not authorize new privileges, host changes, merges or releases.

Read current M12 GPU design and owner decisions; implementation requires its own approved write paths. Detect vendor/device/generation and actual kernel/driver/runtime state rather than inferring support. Prefer distro-supported drivers and firmware; use manufacturer repositories only when needed and approved, with reviewed signing keys and package selection. Distinguish NVIDIA Container Toolkit from AMD/Intel device access; preserve existing daemon config and verify generated Compose. Offer, never force, reboots. Do not claim hardware support from mocks or VM-only evidence; document real hardware validation gaps.

Report work performed, checks actually run, findings, blockers and next action. Do not claim acceptance or production readiness without the recorded gates.
