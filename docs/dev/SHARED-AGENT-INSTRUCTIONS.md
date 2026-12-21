<!-- SPDX-FileCopyrightText: 2026 The Homelab Control Authors -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# Homelab Control — Shared Agent Instructions

Repository: KRDucky/Homelab-Control

Applicable agents: OpenAI Codex and Claude Code.

## Before starting

- Synchronize with origin/main without overwriting local work.
- Read AGENTS.md, CLAUDE.md and their mandatory documentation.
- Inspect current source, ADRs, owner decisions, open issues, branches and pull requests.
- Check whether the assigned functionality already exists or is being implemented.
- Reuse existing code rather than creating competing implementations.
- Work in a dedicated branch and isolated Git worktree.
- Report conflicting requirements or authorization boundaries.

## Engineering constraints

- Keep Homelab Control independent of Webmin.
- Preserve the existing Go, Rust, React, TypeScript and SQLite architecture.
- Follow the standard-library-only Go policy.
- Prefer native Linux tools over reimplementing system utilities.
- Do not introduce unnecessary dependencies, daemons or services.
- Treat memory and CPU efficiency as core requirements.
- Preserve the typed privilege boundary.
- Do not introduce arbitrary shell execution.
- Preserve RBAC, CSRF, audit, operation locking and target revalidation.
- Do not add privileged write capabilities without specific owner authorization.
- Do not expose services publicly by default.
- Preserve administrator-managed configurations.
- Never modify production disks, arrays, networks or services during testing.

## Testing

- Run applicable tests and make check before committing.
- Run Go tests as a non-root user.
- Perform Graphify dependency and impact review against the correct source revision.
- Fix confirmed actionable findings and rerun affected tests.
- Include regression tests for every confirmed defect.
- Include allocation and performance benchmarks where applicable.
- Full-function claims require installed-build testing in disposable VMs on each claimed supported distribution.
- Debian and Ubuntu remain the primary release targets.

## Deliverables

- Focused implementation or audit report.
- Tests and supporting fixtures.
- Documentation updates where necessary.
- Security and performance implications.
- Graphify findings and remediation evidence.
- Exact test commands and results.
- Known limitations and blockers.
- Dedicated branch and reviewable commit or pull request.

## Completion rules

Do not merge, activate production functionality or proceed into another milestone without owner approval.

Do not claim a feature is implemented, tested or accepted without supporting evidence.

If the task is already complete, report the evidence and remaining gaps rather than duplicating the work.
