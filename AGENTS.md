<!-- SPDX-FileCopyrightText: 2026 The Homelab Control Authors -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# AGENTS.md — Codex guidance for Homelab Control

Read and follow the existing `CLAUDE.md` and its mandatory reading order, and [`docs/dev/SHARED-AGENT-INSTRUCTIONS.md`](docs/dev/SHARED-AGENT-INSTRUCTIONS.md) (owner, shared by Codex and Claude Code). It is the shared project policy, not a suggestion. Resolve historical status against newer recorded owner decisions, current source, ADR status and PR evidence. If constraints conflict, report the conflict rather than silently expanding authorization.

Use relevant repository skills under `.agents/skills/` for focused work. They summarize workflows and do not replace project documents or owner decisions. Preserve the independent project, existing Go/Rust/React/TypeScript architecture, typed privilege boundary, explicit scopes, audit, native tools and current distro policy. No arbitrary root execution, production mutation, destructive host tests, new dependencies or new write capabilities outside approved scope. Keep development, review, merge and production activation separate.

Follow `docs/project/08-TESTING-AND-ACCEPTANCE.md`: Graphify impact review for code tests, confirmed findings fixed and retested, real disposable-VM proof for full functionality, and honest reporting. Run existing applicable checks before committing; Go tests non-root. For unavailable checks disclose the blocker. Never fabricate evidence. Do not proceed to another milestone or merge without owner acceptance. No new external integration or tool installation is authorized by these instructions.
