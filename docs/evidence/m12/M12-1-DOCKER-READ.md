<!--
SPDX-FileCopyrightText: 2026 The Homelab Control Authors

SPDX-License-Identifier: GPL-3.0-or-later
-->

# M12-1 read-only Docker views (hc-docker-probe): disposable-VM end-to-end

Status: **checkpoint evidence, not M12-1 acceptance.** Owner acceptance is a separate decision.

Tested artifact: `homelab-control_0.0.0+git.7473fe63_amd64.deb` (sha256
`3aadbb433906073581619ea3eb7feb37e86cd25e9bb3052689285b240a7330b3`), built with `make deb` from branch
`feat/m12-1-docker-readonly` at `7473fe63`. `make check` passed at that commit (rpm, arch, spdx-tools, RustSec,
reuse and shellcheck steps skipped locally; CI runs them). The Graphify review was `complete`, indexed at
`7473fe63`.

Guests were qcow2 overlays of preserved base images (pool `claude-vms-zfs`), with cloud-init, per-VM client keys
and pinned host keys, and autostart off. Both shut down by ACPI after the run (no forced power-off). Docker came
from the distribution archive only (`docker.io` and the distribution Compose package); no third-party repository
was added.

| Guest | Version | Kernel | systemd | Docker / Compose | Result |
|---|---|---|---|---|---|
| `m12-1-docker-7473fe63-debian` | Debian 13 (trixie), UEFI | 6.12.118+deb13-amd64 | 257.13 | 26.1.5+dfsg1 / 2.26.1 (`docker-compose`) | 66/66 |
| `m12-1-docker-7473fe63-ubuntu` | Ubuntu 26.04.1 LTS, BIOS | 7.0.0-43-generic | 259.9 | 29.1.3 / 2.40.3 (`docker-compose-v2`) | 66/66 |

### Docker CE from Docker's apt repository

The owner decided on 2026-12-18 that Docker's apt repository is the primary source (design: #213, "Installing
Docker"). The same 66 checks were rerun on fresh guests with Docker CE instead of the distribution packages, using
`homelab-control_0.0.0+git.a9f03772_amd64.deb` (sha256
`ae8e665c7e0e6e9ca3ca947783ce3f8374f917c92789f08cc906b8c0368cb80e`; the helper code is unchanged since `7473fe63`).

How the repository was set up in each guest (test setup only; the M12-2a installer is not part of this PR):
- the key came from `https://download.docker.com/linux/{debian,ubuntu}/gpg`;
- the run stopped unless its primary fingerprint was `9DC858229FC7DD38854AE2D88D81803C0EBFCD88` (both: match;
  key file SHA-256 `1500c1f5…b3a570`, as in the design);
- the key was written to `/etc/apt/keyrings/docker.asc`, with a deb822 `/etc/apt/sources.list.d/docker.sources`
  (`Suites` = `VERSION_CODENAME`, `Components: stable`, `Signed-By` that keyring);
- the packages were `docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin
  docker-ce-rootless-extras`.

No distribution Docker package was installed. `apt-cache policy` shows each package installed from Docker's
repository.

| Guest | Version | Suite | docker-ce / CLI | containerd.io | Compose plugin | buildx | Result |
|---|---|---|---|---|---|---|---|
| `m12-1-docker-ce-a9f03772-debian` | Debian 13, UEFI | `trixie` | 5:29.10.2-1~debian.13~trixie | 2.4.3 | 5.8.1 | 0.39.1 | 66/66 |
| `m12-1-docker-ce-a9f03772-ubuntu` | Ubuntu 26.04.1, BIOS | `resolute` | 5:29.10.2-1~ubuntu.26.04~resolute | 2.4.3 | 5.8.1 | 0.39.1 | 66/66 |

Rootless used `dockerd-rootless-setuptool.sh` from `docker-ce-rootless-extras`. On Ubuntu, the AppArmor profile
for `/usr/bin/rootlesskit` that the `apparmor` package ships covered Docker's `rootlesskit` as well. The helper
found the engine, the CLI and the Compose plugin (`/usr/libexec/docker/cli-plugins`) with nothing to install.
`systemd-analyze security` gave 1.1 on both guests. Both shut down by ACPI. No product fix was needed.

### Ubuntu 26.10 (`stonking`), both Docker sources

The owner asked for support of Ubuntu's interim `.10` releases. The same 66 checks ran on Ubuntu 26.10 with
`homelab-control_0.0.0+git.843fd74c_amd64.deb` (sha256
`b459c1664325ba8bb48fcb34911740e1110131b4e5c875438cc6207e3e3e1883`; the helper code is unchanged since `7473fe63`).

Base image: `stonking-server-cloudimg-amd64.img` from `cloud-images.ubuntu.com/stonking/current/`, stored read-only
as `ubuntu-26.10-base.img` (pool `claude-vms-zfs`). Verification:
- sha256 `6a412b880c4ba62ce0a4834eebaf62dcc922471f186198871694284799e18680`, equal to the entry in `SHA256SUMS`;
- `SHA256SUMS.gpg` checked with `gpgv` against the host's `ubuntu-keyring`
  (`/usr/share/keyrings/ubuntu-cloudimage-keyring.gpg`): a good signature by "UEC Image Automatic Signing Key"
  `D2EB44626FDDC30B513D5BB71A5D6C4C7DB87C81` (signed 2026-12-03).

| Guest | Release (`lsb_release`) | Kernel | systemd | Docker source | Engine / Compose | Result |
|---|---|---|---|---|---|---|
| `m12-1-u2610-843fd74c-distro-r2` | Ubuntu 26.10 `stonking` | 7.3.0-11-generic | 261.3 | `docker.io` + `docker-compose-v2` | 29.7.2-0ubuntu1 / 2.40.3+ds2-0ubuntu2 | 66/66 |
| `m12-1-u2610-843fd74c-ce-r2` | Ubuntu 26.10 `stonking` | 7.3.0-11-generic | 261.3 | Docker's apt repository, suite `stonking` | 5:29.10.2-1~ubuntu.26.10~stonking / 5.8.1 (containerd.io 2.4.3, buildx 0.39.1) | 66/66 |

For the Docker CE guest, the repository was set up as in the Docker CE run above. The key's primary fingerprint
matched the pinned value, and `apt-cache policy` shows each package installed from `stonking`. Rootless worked on
both guests. `systemd-analyze security` gave 1.1. Both guests shut down by ACPI. No product fix was needed.

The first attempt (`m12-1-u2610-843fd74c-{distro,ce}`, 65/66 each, kept) hit a harness problem. On 26.10,
`/bin/busybox` is a dynamically linked build, and the static binary is `/usr/bin/busybox-static`. So the
imported fixture image could not start: every container exited with 255 (`exec /bin/sleep: no such file or
directory`). The API reported those containers as exited with no ports, which was correct; only the check that
expects a healthy `media` container failed.

Harness changes:
- the fixture now uses the static binary and stops if the binary is not statically linked;
- the shutdown trap now powers off only a guest that is still `running` after the ACPI wait (one guest was
  already off when the old check called `virsh destroy`, which only errored);
- the distro rerun's guest got a new DHCP address after the reboot, so its post-reboot steps were resumed with
  `resume-after-reboot.sh`, which looks up the address again.

## Fixtures (in the guests only)

Five Compose projects, each with PUID 1000, TZ Europe/Berlin, UMASK 002, a canary secret in the environment and
in a label, a `/srv/appdata/<p>:/config` bind, a named volume, a loopback port and a healthcheck, all on a
`proxy` network:

- `media` in `/srv/stacks/media` with `homecontrol.json`;
- `tools` in `/srv/stacks/tools`, without the marker;
- `watch` in `/opt/dockhand/watch`;
- `gitproj` in a git checkout in `/home/tester/gitproj`;
- `unk` in `/var/tmp/unk`.

Plus a standalone container, a created (stopped) container, a re-tagged image and a dangling image. The image
was built locally with `docker import`, so no registry pull was needed. A rootless daemon ran for uid 1000 (the
distribution's `dockerd-rootless-setuptool.sh`, lingering user) with one container.

## What was checked

Each check compares the API with an independent observation in the guest: the `docker` CLI, `systemctl`,
`timedatectl` and files.

- Package: the helper socket is not enabled, the opt-in marker is shipped, and neither `hc-api` nor the broker
  account is in the `docker` group.
- Access: 401 anonymous, and 403 for a user without `docker.read` on all three routes. `docker.compose.read`
  does not grant access.
- Helper off: 200 with `helper: disabled` and enable guidance.
- Default config (no `docker.json`):
  - one rootful endpoint `system`, with engine and API versions equal to `docker version`;
  - containers, states, images (dangling flagged), volumes, networks and Compose projects equal the CLI;
  - the `proxy` network is flagged proxy-like with 5 attached containers;
  - bind, volume, port and health details for `media`;
  - owners: `gitproj` is `git`, the others are `unknown`.
- Detect suggestions:
  - appdata root `/srv/appdata` (5 `/config` binds), stacks root `/srv/stacks`;
  - PUID, PGID, TZ and UMASK equal the fixtures, and the proxy network is suggested;
  - host timezone equals `timedatectl`;
  - the running but unconfigured rootless daemon for uid 1000 is reported.
- File config (system plus a rootless endpoint, `stacksRoot`, a Dockhand root):
  - owners `media`=homecontrol, `watch`=dockhand, `gitproj`=git, `tools` and `unk` unknown, with evidence;
  - the rootless endpoint is reachable through the unit's `ProtectHome=read-only` and reports rootless, uid
    1000;
  - its containers equal the rootless `docker ps -a`.
- Fail closed:
  - a group-writable `docker.json`, an unknown field or a symlinked file gives `unavailable` with a reason;
  - a rootless endpoint pointing at the root-owned socket is refused;
  - a malformed id gives 400 and an unknown id gives 404.
- Opt-out: with the marker removed and the socket still enabled, the page reads `disabled` (see finding 1).
- Daemon stopped: that endpoint is unreachable with a short reason while the rootless one stays reachable;
  inventory is 200 with `helper: unavailable`.
- Read-only: a fingerprint of containers, images, volumes and networks is equal before and after every view.
- Redaction: no canary, non-Compose label, socket path or volume mountpoint appears in any response body.
- Audit: `docker.inventory.read endpoint=system` and `endpoint=tester` and the detect step are recorded, with
  no canary, project path or socket path.
- Unit: `systemd-analyze security` overall exposure 1.1 on both guests.

## Findings fixed during the run

1. **Product, `7473fe63`.** With the marker removed but the socket still enabled, systemd accepts the
   connection, skips the service on `ConditionPathExists` and closes the socket unread. The broker saw
   ECONNRESET and reported `error`. It now reports `disabled`, with guidance naming the marker and the
   journal. A regression test closes the connection unread. Seen on both distributions at `00960b93`.
2. **Harness.** `docker import -q` does not exist. The rootless script was copied to `/tmp` before a reboot.
   An extra AppArmor profile for `rootlesskit` conflicted with the profile Ubuntu 26.04 already ships (the
   shipped profile is enough). The image comparison missed untagged images. Audit was read from a log file
   instead of `GET /api/v1/audit`. The first runs (`00960b93`, 57/65 Ubuntu and 58/65 Debian) are kept as
   evidence.

## Limits

- Volume sizes are not reported (no `/system/df` call).
- The backend does not yet report a `docker` capability for navigation; the UI PR adds it (see
  `docs/m12/UI-HANDOFF.md`).
- No write path exists in M12-1. Fedora and Arch are not tested (owner: later).

## Evidence

Host: `/mnt/tank/claude-vms/artifacts/m12-1-docker-7473fe63/` (per guest: `check.log`, `setup.log`,
`rootless-setup.log`, `guest-facts.txt`, `journal.txt`, `evidence/*.json`, `systemd-analyze-security.txt`;
`harness/`). First attempt: `/mnt/tank/claude-vms/artifacts/m12-1-docker-00960b93/`. Docker CE run:
`/mnt/tank/claude-vms/artifacts/m12-1-docker-ce-a9f03772/` (adds `apt-policy.txt` per guest, with the
`docker.sources` file and the key record). Ubuntu 26.10: `/mnt/tank/claude-vms/artifacts/m12-1-ubuntu2610-843fd74c/`
(`harness-distro/`, `harness-ce/`, base-image `SHA256SUMS`, `gpgv.txt` and `ubuntu-26.10-base.img.sha256`).
