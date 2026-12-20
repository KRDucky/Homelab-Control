<!-- SPDX-FileCopyrightText: 2026 The Homelab Control Authors -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# M12-1: read-only Docker views

**Status: implemented, awaiting owner acceptance.** Design: [APP-STORE-AND-COMPOSE-MANAGER.md](APP-STORE-AND-COMPOSE-MANAGER.md),
ADR 0017 and ADR 0008 Amendment 22 (both Proposed). UI brief for Claude Design: [UI-HANDOFF.md](UI-HANDOFF.md).
Nothing in M12-1 changes Docker or the filesystem.

## What it does

| API | Scope | Shows |
|---|---|---|
| `GET /api/v1/docker/endpoints` | `docker.read` | Configured daemons, reachability, engine version, rootful or rootless |
| `GET /api/v1/docker/endpoints/{id}/inventory` | `docker.read` | Compose projects with owner and evidence, containers, images, volumes, networks |
| `GET /api/v1/docker/onboarding/detect` | `docker.read` | Installed components, daemons, existing projects, suggested presets |

`docker.read` is not a default scope. Grant it with `hlctl user add ... --scopes docker.read,...` for new accounts,
or by adding it to an account in `users.json`.

## Turning it on

The package installs the helper `hc-docker-probe`, its socket unit and the opt-in marker
`/etc/homelab-control/docker-probe.enabled`, but does not enable the socket:

```sh
sudo systemctl enable --now homelab-control-docker-probe.socket
```

To turn it off again, disable the socket or remove the marker. Until it is on, the views answer
`helper: "disabled"` with this instruction.

## Endpoints (`/etc/homelab-control/docker.json`)

Without the file, Homelab Control reads one rootful endpoint, `system`, at `/var/run/docker.sock` (owner decision
2026-12-18: rootful by default). To name a stacks root, other managers' roots or rootless daemons, create the file
as root (mode `0644` or `0640`, owned by root, not a symlink):

```json
{
  "version": 1,
  "stacksRoot": "/srv/stacks",
  "managers": [{ "kind": "dockhand", "root": "/opt/dockhand" }],
  "endpoints": [
    { "id": "system", "label": "System Docker", "mode": "rootful", "socket": "/var/run/docker.sock" },
    { "id": "alice", "label": "Rootless (alice)", "mode": "rootless", "uid": 1000, "socket": "/run/user/1000/docker.sock" }
  ]
}
```

- `id`: lower-case letters, digits, `-` and `_`, at most 32 characters; used in URLs.
- `mode: rootless` needs the owning `uid`. The socket must be owned by that uid; a rootful socket must be owned by
  root. A world-writable socket is refused.
- `managers[].kind`: `arcane`, `dockhand` or `komodo`. Projects whose working directory is under that root are
  shown as managed by it.
- Unknown fields, a group- or world-writable file, or a symlink make every view answer `helper: "unavailable"`
  with the reason. Nothing falls back silently.

## Project owners

| Owner | Evidence |
|---|---|
| `homecontrol` | Working directory under `stacksRoot` and `homecontrol.json` in it (a regular file) |
| `arcane`, `dockhand`, `komodo` | Working directory under that manager's configured root |
| `git` | `.git` in the working directory |
| `unknown` | None of the above |

Every project lists its evidence. Every project except `homecontrol` is marked `adoptionRequired`; later write
phases refuse those until they are adopted (M12-2).

## What is never returned

Container environment (detect reads only `PUID`, `PGID`, `TZ` and `UMASK`, from at most 200 containers), commands,
labels outside the Compose set, volume mountpoints, container IP addresses, socket paths and Docker's own error
text. Lists stop at 500 containers, 1000 images and volumes and 256 networks (`truncated: true`).

## Validation

Unit, guard and API tests: `backend/internal/dockerinfo`, `backend/internal/dockerprobe` (fake daemon on a real
Unix socket), `backend/internal/broker/ops/docker_test.go`, `backend/internal/api/docker_test.go`,
`TestDockerProbeHelperConfined`. Disposable-VM runs of the installed package: see
[`../evidence/m12/M12-1-DOCKER-READ.md`](../evidence/m12/M12-1-DOCKER-READ.md).

## Limits

- Volume sizes are not shown (they need Docker's slow disk-usage call).
- Docker Engine from Docker's own repository is detected the same way (same paths), but the runs used the
  distribution packages only.
- Detect suggests; it saves nothing. Onboarding apply, Compose lifecycle and the networks manager are later phases.
