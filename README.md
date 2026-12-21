# Homelab Control

Homelab Control is an independent, open-source Linux server administration platform for homelabs and
NAS machines. It is built from its own components:

- **`hc-api`**: an unprivileged Go web service with sign-in by the host's own accounts, persistent
  sessions, CSRF and Origin checks, and a versioned OpenAPI contract. It embeds the web UI.
- **`hc-broker`** authenticates local callers and exposes a closed set of typed reads and
  changes. It has no general shell or arbitrary command interface
  ([ADR 0001](docs/adr/0001-privilege-boundary.md), [ADR 0008](docs/adr/0008-broker-design.md)).
- **A React/TypeScript web UI** that talks only to the `hc-api` API.
- **`hlctl`**: a command-line tool for local user management and audit-log verification.

The direction is a modular, safety-first homelab manager: storage, software, networking, containers and
more, each as an independent module behind the same typed, audited privilege boundary. The roadmap is in
[`docs/project/04-ROADMAP.md`](docs/project/04-ROADMAP.md) and [`docs/m2/M2-ROADMAP.md`](docs/m2/M2-ROADMAP.md).
See [Current status](#current-status) for the difference between source, releases and acceptance.

Homelab Control is an independent project. It is not a fork of Webmin, contains no Webmin code, and is
not affiliated with or endorsed by the Webmin project.

![Homelab Control dashboard: host, processor, memory, storage, network and module status from a test VM](docs/screenshots/overview-desktop.png)

<sub>The dashboard at capture time (before ADR 0018), signed in with a read-only test account on a disposable Ubuntu 26.04
VM. More screenshots: [Web UI screenshots](#web-ui-screenshots).</sub>

## Current web interface

The React/TypeScript interface is **Homelab Control's own UI**. Its navigation and routes do not include a Webmin or legacy-Webmin page. Modules appear according to API-reported capabilities, configured module enablement and the signed-in account's permissions.

The current UI source contains these module groups:

| Navigation group | Pages in the current frontend |
|---|---|
| Dashboard | Overview (dashboard and detailed host report) |
| System | Services, Hardware, Host settings, Software |
| Storage & files | Storage, MergerFS, ZFS, LVM, Btrfs, Ext4, mdadm, F2FS, XFS, Files |
| Network & applications | Ports, Bonds, Firewall, Traefik |
| Administration | Audit; session management is available from the account menu |
| Appearance | Built-in themes and Theme Studio |

Not all modules or operations are available on every installation. A module's availability and permitted actions depend on the host, broker, installed dependencies, and account scopes. Showing a module in the frontend source does **not** imply that all its backend operations are production-ready; consult [current status](#current-status) and the milestone acceptance records.

## Web UI screenshots

Screenshots of revision `f8a259b`, taken with Playwright (Chromium, 1440 × 900; phones
390 × 844) on a **disposable Ubuntu 26.04.1 VM** with the privileged broker and the read-only storage
helper enabled, signed in with a **read-only test account**. The storage shown is **test data on blank
virtual disks** created for the capture: an LVM volume group on a virtual SATA disk, a ZFS mirror, a
Btrfs filesystem and a MergerFS pool with a SnapRAID configuration; the NVMe and SATA disks are QEMU's
emulated drives. Nothing here is a production system. Procedure and checks:
[`docs/evidence/ui/SCREENSHOTS.md`](docs/evidence/ui/SCREENSHOTS.md).

<table>
<tr>
<td width="32%"><img src="docs/screenshots/navigation-desktop.png" alt="Sidebar with the Dashboard, System, Storage &amp; files, Network &amp; applications and Administration groups"></td>
<td><img src="docs/screenshots/storage-desktop.png" alt="Storage page after a probe: test disks with identifiers, size, use and SMART health"></td>
</tr>
<tr>
<td><sub><b>Navigation.</b> Modules grouped by area. "Limited" marks a module that works with reduced data on this host.</sub></td>
<td><sub><b>Storage</b> after <i>Probe storage</i>: lsblk, smartctl and pvs/lvs run by the read-only helper. SATA and NVMe SMART health is read; virtio disks have no SMART. Filtered to the VM's test disks.</sub></td>
</tr>
</table>

| | |
|---|---|
| ![Services](docs/screenshots/services-desktop.png) **Services**: systemd units with state; start, stop, restart, enable and the closed systemctl verbs are plan → confirm → apply (not used by this read-only account). | ![Hardware](docs/screenshots/hardware-desktop.png) **Hardware**: DMI identity and drives with stable identifiers and confidence labels. |
| ![Software](docs/screenshots/software-desktop.png) **Software**: installed packages, update preview, sources, APT preview, APT settings and mirrors (Debian/Ubuntu). | ![Files](docs/screenshots/files-desktop.png) **Files**: browsing of administrator-allowed roots (here a test share). |
| ![ZFS](docs/screenshots/zfs-desktop.png) **ZFS**: kernel module, tooling and mounted datasets (read-only; pool topology and health are not shown yet). | ![MergerFS](docs/screenshots/mergerfs-desktop.png) **MergerFS / SnapRAID**: pools with per-branch capacity, configured mounts and SnapRAID configuration checks. |
| ![LVM](docs/screenshots/lvm-desktop.png) **LVM** shows read-only inventory. The current page uses the storage helper for volume groups, logical volumes and physical volumes. | ![Btrfs](docs/screenshots/btrfs-desktop.png) **Btrfs**: kernel support, tooling and mounted filesystems (read-only). |
| ![Ports](docs/screenshots/network-ports-desktop.png) **Port use**: listening sockets with their process, systemd socket or account, and bind scope (firewall rules are not applied here). | ![Firewall](docs/screenshots/network-firewall-desktop.png) **Firewall**: the active backend and its saved configuration (read-only; the live kernel ruleset is not read). |
| ![Bonds](docs/screenshots/network-bonds-desktop.png) **Bonds / LACP**: kernel bonding inventory. Shown as *Limited*: the test VM has no bond. | ![Theme Studio](docs/screenshots/theme-studio-desktop.png) **Themes & Theme Studio**: built-in themes and browser-local theme editing. |

**Light theme (Daybreak) and phones:**

<table>
<tr>
<td width="40%"><img src="docs/screenshots/theme-daybreak.png" alt="Dashboard in the Daybreak light theme"></td>
<td width="30%"><img src="docs/screenshots/overview-mobile.png" alt="Dashboard on a phone"></td>
<td width="30%"><img src="docs/screenshots/navigation-mobile.png" alt="Navigation drawer on a phone"></td>
</tr>
<tr>
<td><sub>Dashboard in <b>Daybreak</b> (the light theme; the screenshots above use <b>Midnight</b>).</sub></td>
<td><sub>Dashboard on a phone.</sub></td>
<td><sub>Navigation drawer on a phone.</sub></td>
</tr>
</table>

**Not shown as working:** the Traefik reverse-proxy page needs a configured Traefik extension, which the test
VM does not have; its honest unavailable state is in [`traefik-desktop.png`](docs/screenshots/traefik-desktop.png).
ext4, XFS, f2fs and Software RAID pages exist but are not pictured; f2fs is *Limited* on this VM (no
`dump.f2fs`). Screenshots show the interface, not production acceptance of a module; see
[current status](#current-status).

## Current status

This overview describes the source tree. Availability depends on enabled modules, account scopes,
installed helpers and host support. A merged change alone does not establish installed-system
validation, owner acceptance or activation.

### Accounts

Homelab Control has no accounts of its own ([ADR 0018](docs/adr/0018-system-account-login.md)).
Sign in with an account on the host that may use sudo: uid 1000 or above, a login shell,
and a member of the `sudo` group. `root` can sign in only while the root account is enabled (it is
locked on Ubuntu); the pages then warn against it. The password is the account's own
system password, checked by the broker. Such an account can do everything the installed modules
offer. Disruptive changes ask for the same password again (the sudo password prompt).
Taking the account out of the `sudo` group ends its access within 10 seconds.
The `users.json` file and `hlctl user` of earlier releases are no longer used; an upgrade leaves the
old file in place, and purging the package removes it.

### Published release
The only published release is the **unsigned development prerelease
[`v0.1.0-dev.1`](https://github.com/KRDucky/Homelab-Control/releases/tag/v0.1.0-dev.1)**
(Debian/Ubuntu `.deb`, and, in that prerelease only, a Fedora/openSUSE `.rpm` and an Arch `.pkg.tar.zst`,
plus binaries, source archive, SBOM and `SHA256SUMS`). The current release targets are Debian and Ubuntu.
See the release process and signing policy
([`docs/release/RELEASING.md`](docs/release/RELEASING.md), [ADR 0009](docs/adr/0009-release-pipeline-and-signing.md)).
Do not use the source inventory below as a feature list for that prerelease.

### Implementation in the source tree

| Area | Examples and limits |
|---|---|
| Authentication | Sign-in with the host's sudo-capable accounts, a sudo password prompt for disruptive changes, persistent sessions and session revocation ([ADR 0018](docs/adr/0018-system-account-login.md)). There is no single sign-on. |
| Services | Unit inventory, logs, unit contents, lifecycle, enablement and closed systemctl operations. The November 2026 [owner decision](docs/STATUS.md#production-service-management-2026-11-21) covers service management. |
| Hardware and storage | DMI, drive identity, manual bay layouts and optional SMART and LVM probes. Partition, ext4 format and drive replacement workflows have separate permissions and prerequisites. |
| Software and files | Package inventory, previews, APT configuration and mirrors. File operations are confined to configured roots. |
| Network and applications | Network inventory, Traefik integration and [Docker inventory](docs/m12/M12-1-READ-ONLY-DOCKER.md). [Compose lifecycle evidence](docs/evidence/m12/M12-2-COMPOSE-LIFECYCLE.md) is partial. |
| Audit | SQLite API trail, broker log, operation journal and a Rust retention worker for the API trail. See [retention and verification](docs/security/AUDIT-LOG.md). |
| Extensions | Browser-local Theme Studio, [theme SDK](sdk/theme/) and [declarative plugin SDK](sdk/plugin/). Manifest validation alone does not install a plugin. |

### Verification
The [CI workflow](.github/workflows/ci.yml) defines automated checks.
[Milestone evidence](docs/evidence/) and [dated status reports](docs/STATUS.md) describe specific
revisions and environments. Check the revision, distribution and tested operations before relying
on a result.

## Quick start (development)
Use the [development prerequisites](docs/dev/DEVELOPMENT.md#requirements), including the
Rust target and C compiler for the retention worker. Sign-in checks passwords in the root broker,
which belongs only on a disposable machine. This loopback example uses the test-only stand-in
broker instead, with one fixture account (`dev`) in a private development directory.

```bash
make build
mkdir -p .dev/etc && chmod 700 .dev
printf 'dev:x:1000:100::/home/dev:/bin/bash\n' > .dev/etc/passwd
printf 'sudo:x:27:dev\n' > .dev/etc/group
read -rs PW && printf '{"admins":{"dev":"%s"},"others":{}}\n' "$PW" > .dev/accounts.json; unset PW
python3 tests/integration/fake_broker.py .dev/broker.sock .dev/accounts.json &
build/hc-api -dev-insecure-http -listen 127.0.0.1:9180 -broker-socket .dev/broker.sock -dev-etc-dir .dev/etc -state-db .dev/state.db
# open http://127.0.0.1:9180/ and sign in as dev
```
The stand-in answers only the password check, so pages that need the broker report it unavailable.
See [`docs/dev/DEVELOPMENT.md`](docs/dev/DEVELOPMENT.md).
Tests: `make check`. Building from a release source archive: [`BUILDING.md`](BUILDING.md).

## Repository map
| Path | What it is |
|---|---|
| `backend/` | Go API, broker, CLI and helpers, plus the Rust audit retention worker |
| `frontend/` | React/TypeScript UI (`app/`) and design tokens (`design-system/`) |
| `schemas/` | OpenAPI contract and JSON schemas |
| `sdk/` | Theme and plugin development kits |
| `packaging/` | systemd units, the Debian/Ubuntu package, later Fedora and Arch scripts, release pins |
| `tests/`, `dev/` | Integration, end-to-end, security and packaging tests; disposable container and VM setup |
| `docs/` | Specifications, ADRs, threat model, compliance records, plans and test evidence |

## Security model
The unprivileged `hc-api` cannot spawn processes. Health and login routes are public.
Other routes require a session and enforce any required scopes. Non-GET requests require an
allowed Origin. Login creates the session. Other non-GET requests and selected sensitive reads
also require the session CSRF token.

The broker checks the calling UID on its Unix socket. Its [operation registry](backend/internal/broker/ops/)
includes changes to services, host settings, APT configuration and storage. Dedicated helpers
have their own restrictions. Review the [write authorization design](docs/adr/0011-write-operation-authorization.md)
and [broker checklist](docs/dev/BROKER-WRITE-OPERATIONS.md) for plan tokens, target revalidation
and journaling. The API still checks a scope on every route; since ADR 0018 a signed-in
administrator holds them all.

Threat model: [`docs/security/THREAT-MODEL.md`](docs/security/THREAT-MODEL.md).

## License
Homelab Control's own code is licensed under **GPL-3.0-or-later** ([`LICENSE.md`](LICENSE.md)), with
these **MIT** exceptions: the SDK (`sdk/`), schemas including the OpenAPI contract (`schemas/`), theme
definitions (`themes/`, the draft theme schema and example themes under `docs/ui/`) and the reusable design
tokens (`frontend/design-system/`, `docs/ui/hcis/tokens/`). Exact per-file boundaries are in
[`REUSE.toml`](REUSE.toml) and in SPDX headers. Copyright 2026 The Homelab Control Authors
([`AUTHORS.md`](AUTHORS.md)). Contributions follow [`CONTRIBUTING.md`](CONTRIBUTING.md).

Third-party components in release artifacts and their notices:
[`docs/compliance/THIRD-PARTY-NOTICES.md`](docs/compliance/THIRD-PARTY-NOTICES.md) (installed with every
package). Provenance and attribution: [`NOTICE.md`](NOTICE.md). Compliance record:
[`docs/compliance/LICENSE-AUDIT.md`](docs/compliance/LICENSE-AUDIT.md). The dependency inventory and
open-source license review requirements are in
[`docs/compliance/DEPENDENCY-LICENSES.md`](docs/compliance/DEPENDENCY-LICENSES.md).

### Create your own theme

The [Theme Development Kit (TDK)](sdk/theme/README.md) provides a dependency-free validator, CLI, schema and four starters. Create and preview themes in **Appearance → Themes & Theme Studio**, then export a single `.hltheme` file. Theme preferences stay in your browser; themes change colours without changing layout or permissions.
