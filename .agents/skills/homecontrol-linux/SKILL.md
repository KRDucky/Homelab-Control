---
name: homecontrol-linux
description: "Implement Linux service, APT/dpkg, udev, file permission or host administration features."
---

<!-- SPDX-FileCopyrightText: 2026 The Homelab Control Authors -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# HomeControl linux

Read root AGENTS.md and applicable project docs first. Follow recorded owner authorization and current source; these instructions do not authorize new privileges, host changes, merges or releases.

Read current architecture, distro packaging and relevant module ADRs. Prefer native distro tools, not a replacement stack. Use approved typed command arguments, scoped privileges and known paths. Detect actual distro/tool capability and report unsupported states. For package sources, inspect keys, pin provenance and require explicit approval; never curl-pipe-shell. For chown/chmod use configured roots, no symlink traversal, mount boundaries and protected path policy; preview and revalidate before changes. Use Debian/Ubuntu first and consult current support policy including interim releases. Test installation and failure paths on disposable guests.

Report work performed, checks actually run, findings, blockers and next action. Do not claim acceptance or production readiness without the recorded gates.
