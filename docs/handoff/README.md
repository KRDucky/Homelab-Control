<!-- SPDX-FileCopyrightText: 2027 The Homelab Control Authors -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# Homelab Control handoff · 2027-01-02

Engineering and storage monitoring are paused by owner request. Keep both paused until the owner resumes work. This checkpoint covers main at `7705cfd8485649682a70503f39d699df6b09ec91`. No release, merge or deployment is authorized by this document.

## Where to resume

1. Fetch current main and compare it to the checkpoint. Start with the [storage safety checklist](storage.md). Preserve local worktrees and evidence until each unpublished delta has been reconciled.
2. Recreate disposable infrastructure from verified sources. The previous project VMs and dedicated images were removed. Check host container inventory separately before provisioning. Never use real storage for destructive tests.
3. Target Ubuntu Server 26.10. Build and validate offline on Debian 13 and retain Ubuntu 26.04 compatibility. PRs #252 and #253 merged before the pause. Discard the superseded #253 path workaround. Retest invalid package inputs and require rejection before either install.
4. After storage passes all gates, resume the next eligible backlog item in priority order.

## Other unfinished work

- **Maintenance scheduling** remains off by default. Verify restart service visibility, lock identity and logind in disposable guests. Keep unattended updates disabled pending a reviewed transaction provider that holds package locks throughout execution and an approved repository trust policy.
- **Networking and firewall** should preserve current managers. Identify configuration ownership per interface and distinguish the firewall manager from the rule engine. Show support by OS and operation in setup docs and UI. Require explicit switching, preview and independent rollback on lost remote access. NetworkManager is optional.

## Acceptance

Run applicable lint, Go vet and tests, Rust Clippy and tests, frontend and release checks against the actual candidate. Verify the filtered diff before publication. Obtain independent Copilot review and Graphify findings on the exact PR head, plus specialist safety checks and hosted CI. Record evidence for each rubric category. Require 90/100 before beta and 95/100 from beta onward. Incomplete coverage stays pending. Refresh reviews after changes.
