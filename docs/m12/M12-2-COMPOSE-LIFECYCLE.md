<!-- SPDX-FileCopyrightText: 2026 The Homelab Control Authors -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# M12-2 part 2: Compose lifecycle, adoption and the YAML/ENV editor

**Status** — Compose lifecycle merged in #218 (`74f9fe9e`), onboarding and permissions in
#217 (`9859cf4d`), followed by #220 and #221. The [Compose](../evidence/m12/M12-2-COMPOSE-LIFECYCLE.md)
and [onboarding](../evidence/m12/M12-2-ONBOARDING-PERMISSIONS.md) checkpoints cover disposable
containers. They do not establish installed VM acceptance or production activation. Docker
installation (M12-2a) is a separate work item. The original design references ADR 0017 item 1,
ADR 0011 and ADR 0008 Amendment 23.

## What it does

| API (`/api/v1/docker/endpoints/{id}/projects/{project}/…`) | Scope | Risk |
|---|---|---|
| `GET source` | `docker.configure` | read: compose files with hashes, `.env` as keys only |
| `POST env/reveal` `{key}` | `docker.configure` + step-up | read: one value, audited by key |
| `POST lifecycle/plan` / `apply` `{action, service?}` | `docker.operate` | up, start, pull: reversible; down, stop, restart, recreate: disruptive (step-up) |
| `POST destroy/plan` / `apply` `{confirm}` | `docker.destroy` | `down --volumes`: destructive (step-up and the typed project name) |
| `POST adopt/plan` / `apply` | `docker.configure` | reversible: records file hashes |
| `POST edit/plan` / `apply` `{file, base, content \| set/unset}` | `docker.configure` | reversible: backup kept |

Every write is plan → confirm → execute (ADR 0011): the plan returns the exact `docker compose` argv, the
consequences, and a single-use plan token (120 s) bound to the helper's digest. None of the three scopes is a
default scope; existing accounts are not changed.

## Path of a write

```
UI → hc-api (session, CSRF, scope, body shape, audit "requested")
   → hc-broker op docker.project.<kind>.apply (token, step-up, per-project lock, journal intent)
   → unix socket → hc-docker-compose (root, opt-in, socket-activated)
        resolve project afresh → recompute digest → refuse unless equal and writable
        → docker compose <closed template>  (rootless: as the endpoint's uid)
   ← outcome + masked output + observed containers → journal outcome → audit outcome
```

- **Ownership gate.** Owner comes from evidence (ADR 0017 item 3). `homecontrol` projects are writable.
  Projects of `arcane`, `dockhand`, `komodo`, `git` or `unknown` are refused ("adopt it before HomeControl changes
  it") until adopted. Adoption records the directory and SHA-256 of each compose file and `.env`. When any
  recorded file changes outside HomeControl, writes are refused again ("changed since it was adopted") and the
  inventory shows `adoptionChanged`. HomeControl's own saves update the record.
- **Rootless directories (HC-013).** A rootless endpoint's container labels are written by an unprivileged user,
  so the root helpers (`hc-docker-compose` and the adoption check in `hc-docker-probe`) open the directory they name
  only when the endpoint's user owns the opened directory (checked on the open descriptor, after any symlink in its
  path). Every project file they read or hash is opened without following a final symlink or blocking on a FIFO,
  and must be a regular file owned by that user. A label that points at another user's files, at a HomeControl
  project under `stacksRoot`, or at a symlink to either is refused before anything is read, written or run. A
  rootless user's project under a root-owned `stacksRoot` directory is refused the same way until that directory
  belongs to the user. Rootful endpoints are unchanged: their users are root-equivalent.
- **Concurrency.** The editor sends `base`, the hash it read; a different current hash is a `conflict`. Plan
  digests cover files, owner, adoption and (for destroy) named and anonymous volume identities, so a change between
  review and apply is refused with nothing run.
- **Validation.** A candidate file is written next to the original (hidden sibling, `0600`, owner kept) and
  checked with `docker compose config --quiet` (which never prints the interpolated model); the exit status is returned
  with diagnostic text withheld. LinuxServer.io images with `init` or `entrypoint` produce a warning.
- **`down -v`.** `down` never takes `--volumes`. Volume removal is the separate `destroy` op under
  `docker.destroy`; its review lists every named volume (label `com.docker.compose.project`) and the number of
  anonymous volumes; the apply needs a step-up and the project name typed exactly.
- **Secrets.** `.env` values are never in argv (`--env-file` names a file), URLs, audit, the operation journal,
  source or review answers. Compose diagnostics are withheld because they can contain interpolated values.

## Limits (honest)

- Builds are not supported (`--no-build`); a service with only `build:` fails `up`.
- A project started with an `--env-file` other than `.env`, or with containers from different compose files, is
  shown but not changed.
- Edits are one file at a time; a crash between rename and journal outcome leaves the new file in place and the
  journal entry `uncertain` (ADR 0011 recovery).
- The API reports command exit status and a mask when output was present. Inspect errors locally.
- Compose's own `include:` and `extends:` files are validated but not hashed; edits to them do not block writes.
