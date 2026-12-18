---
name: homecontrol-review
description: "Review HomeControl diffs, PRs, Graphify impact, tests and owner acceptance evidence."
---

<!-- SPDX-FileCopyrightText: 2026 The Homelab Control Authors -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# HomeControl review

Read root AGENTS.md and applicable project docs first. Follow recorded owner authorization and current source; these instructions do not authorize new privileges, host changes, merges or releases.

Read docs/project/08-TESTING-AND-ACCEPTANCE.md. Verify actual changed/tested SHA and Graphify indexed SHA; inspect affected definitions, callers, dependencies and linked tests including auth/audit/execution. Confirm findings against source, fix authorized actionable findings and rerun affected tests plus impact review. Use local source if index stale and disclose incomplete coverage; documentation-only changes may state N/A with rationale. Follow existing make check/non-root requirements and GitHub Actions evidence. Report exact checks, blockers, findings, remediation and limitations. Do not merge or treat green CI as acceptance; stop for owner approval at milestone boundaries.

Report work performed, checks actually run, findings, blockers and next action. Do not claim acceptance or production readiness without the recorded gates.
