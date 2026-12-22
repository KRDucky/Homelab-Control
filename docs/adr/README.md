# Architecture decision records

| ADR | Title | Status |
|---|---|---|
| [0001](0001-privilege-boundary.md) | Privilege boundary: unprivileged API, typed root broker | **Accepted** 2026-10-16 (direction); not authorization for write ops |
| [0002](0002-api-session-model.md) | API authentication, session and CSRF model | Accepted for M0 |
| [0003](0003-legacy-module-bridge.md) | Legacy Webmin module bridge and migration | **Superseded** by 0016 (2026-11-25) |
| [0004](0004-secrets-storage.md) | Configuration, state database and secrets storage | Proposed |
| [0005](0005-release-and-license-strategy.md) | Release and license strategy | **Accepted** 2026-10-16 (GPL-3.0-or-later core, MIT SDK/schemas/themes/tokens); release mechanics in 0009 |
| [0006](0006-dependency-and-supply-chain-policy.md) | Dependency and supply-chain policy | Accepted for M0 |
| [0007](0007-webmin-fork-maintenance.md) | Webmin fork maintenance and upstream sync | **Superseded** by 0016 (2026-11-25) |
| [0008](0008-broker-design.md) | Privileged broker design: socket activation, peer auth, closed op registry | **Accepted** 2026-10-16 for the 4 read-only M1 ops; Amendment 1 (2026-10-21) `services.unit.logs`; Amendment 2 (2026-10-23, D-4) `root-exec` runner class for reviewed write ops; Amendment 3 (M2-3, **Proposed**) enablement templates; Amendment 4 (M2-6, **Proposed**) hostnamectl/timedatectl templates; Amendment 5 (M4-1b, **Proposed**) read-only package queries; Amendment 22 (M12-1, **Proposed**) read-only Docker views through `hc-docker-probe`; Amendment 23 (M12-2, **Proposed**) Compose lifecycle and editor through `hc-docker-compose`; Amendment 24 (M12-2, **Proposed**) chown/chmod and onboarding folders through `hc-files-perms` |
| [0009](0009-release-pipeline-and-signing.md) | Release pipeline, corresponding source and signing | **Accepted** 2026-10-16, **revised** 2026-10-19: Phase 1 unsigned prereleases; attestations optional; signing deferred. No workflow yet |
| [0010](0010-theme-document-format.md) | Theme document format (`.hltheme` single JSON file) | **Accepted in principle** 2026-10-16; browser-local implementation authorized 2026-10-25 |
| [0011](0011-write-operation-authorization.md) | Write-operation authorization: plan → confirm → execute, step-up, protected units | **Accepted** 2026-10-23 (D-2…D-5, option A); first use: service start/stop/restart (M2-2); M2-3 enablement extension **Proposed**; M2-6 hostname/timezone extension **Proposed** |
| [0012](0012-confined-root-file-listing.md) | Confined-root file listing in unprivileged hc-api (`os.Root`, `files.read`) | **Proposed** 2026-11-07 (file-manager first checkpoint; no broker op) |
| [0013](0013-plugin-isolation-declarative-contributions.md) | Plugin isolation and declarative contributions (`.hlplugin` single JSON file) | **Proposed** 2026-11-07 (M3 plugin SDK first checkpoint; no executable payload) |
| [0014](0014-package-transaction-authorization.md) | Package transaction authorization | **Proposed** 2026-11-23; no writes authorized |

| [0015](0015-package-source-trust.md) | Package source and signing trust | **Proposed** 2026-11-23; no sources enrolled or trusted for writes |
| [0016](0016-independent-project-webmin-removed.md) | Independent project; Webmin removed | **Accepted** 2026-11-25 (owner) |
| [0017](0017-compose-manager-and-app-catalog.md) | Compose manager, Docker endpoints and container app catalog (M12) | **Proposed** 2026-12-18; owner direction decided, no Docker write authorized; M12-1 read-only views implemented, awaiting acceptance |
| [0018](0018-system-account-login.md) | System-account login and sudo-password step-up; app accounts and OIDC removed | **Accepted** 2026-12-21 (owner direction); new root-exec op `auth.verify` (`unix_chkpwd`); implementation awaiting review and VM acceptance |
| [0019](0019-storage-write-helper.md) | Storage write helper (`hc-storage-apply`) for all storage writes | **Proposed** 2026-12-21; implementation authorized (owner: storage writes gated by the sudo password) |

Spec 02 also lists ADRs belonging to later milestones: storage resource identifiers (M5)
and UI theming architecture (M3). Package-source trust (M4) is separately proposed
in ADR 0015; neither proposed M4 ADR authorizes implementation or transactions.
