<!-- SPDX-FileCopyrightText: 2026 The Homelab Control Authors -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# M12 Docker UI handoff (for Claude Design)

The owner asked (2026-12-18) that the Docker web UI be designed and built separately ("I will let claude design
handle that"), with hints left here so the screens match the backend. This file is that brief. It covers what
**exists now (M12-1, read-only; M12-2a, installing Docker)** and marks every later feature as **not available yet**. Do not build controls for
features that are not available. Where a later phase is shown at all, show it as a disabled, labelled affordance
only if the owner asks for one.

Read first: [`../ui/hcis/README.md`](../ui/hcis/README.md), [`../ui/hcis/BRAND-BOOK.md`](../ui/hcis/BRAND-BOOK.md),
and the component docs named below. Contract: `schemas/openapi/homelab-control.v1.yaml`, paths under
`/docker/` and schemas `Docker*`. Product design: [`APP-STORE-AND-COMPOSE-MANAGER.md`](APP-STORE-AND-COMPOSE-MANAGER.md).

## What exists now (M12-1)

| API | Broker op | Returns |
|---|---|---|
| `GET /api/v1/docker/endpoints` | `docker.endpoints.list` | `DockerEndpointList`: helper state, config source, endpoints with reachability and engine version |
| `GET /api/v1/docker/endpoints/{id}/inventory` | `docker.inventory` | `DockerInventoryView`: projects (with owner), containers, images, volumes, networks for one endpoint |
| `GET /api/v1/docker/onboarding/detect` | `docker.onboarding.detect` | `DockerDetectView`: tools present, endpoints, existing projects, suggested presets |

All three need scope **`docker.read`**. It is **not** a default scope: new and existing accounts do not have it
until an administrator grants it. All three are GETs that still need the session's `X-CSRF-Token` header (same
pattern as `getFirewall` in `frontend/app/src/api.ts`). Nothing here changes the host.

### Integration hints for the frontend PR

- Add typed client functions beside the M11 ones in `frontend/app/src/api.ts`, mirroring the `Docker*`
  schemas. Field names are camelCase exactly as in the OpenAPI file.
- There is **no `docker` capability or navigation entry yet** (the UI is not built, so the backend did not add
  one). The UI PR adds a `docker` capability in `backend/internal/api/capabilities.go` (gate on module `docker`
  and scope `docker.read`, path `/docker`, gated by its own module ID like `firewall`) and the `'docker'` member
  of the capability union in `api.ts`. Module `docker` already exists in the module registry
  (`/api/v1/docker`, page path `/docker`), so `/etc/homelab-control/modules.json` can disable it.
- Suggested pages: `/docker` (overview with endpoint switcher and tabs) and `/docker/onboarding` (detect
  step). One page per object type is also fine; the inventory call returns every object type at once, so fetch
  once per endpoint and share the result between tabs.
- The inventory call can take several seconds on a large host (the client allows 50 s). Do not poll it
  automatically more often than every 30 s; offer a Refresh button.

## States every Docker screen must handle

Each response is **HTTP 200 with a `helper` field** for helper problems, so the page can explain what to do.
HTTP errors are reserved for access and transport problems.

| Condition | How it arrives | What to show (HCIS) |
|---|---|---|
| Loading | request in flight | `LoadingState` skeleton rows in the table area |
| Helper not enabled | 200, `helper: "disabled"`, `reason` | `Banner` (notice tone): "Docker views are turned off on this host." Show `reason` (it names `/etc/homelab-control/docker-probe.enabled`) and the admin command `systemctl enable --now homelab-control-docker-probe.socket` as copyable mono text. No retry loop. |
| Helper answered "cannot" | 200, `helper: "unavailable"`, `reason` | `ErrorState`: title "Docker could not be read", body = `reason` verbatim (operator wording such as "the Docker socket does not exist (is the daemon running?)" or a `docker.json` problem), Try again button |
| Helper answer unreadable | 200, `helper: "error"` | `ErrorState`: "The Docker helper's answer could not be read." Try again |
| Endpoint unreachable | `endpoints[].reachable: false`, `reason` | Endpoint row/switcher entry with `StatusPill` Critical "Unreachable" and `reason` as secondary text; inventory for it will come back `unavailable` |
| Mode mismatch warning | `reachable: true` with a `reason` | `StatusPill` Warning "Check mode" + `reason` (configured rootless but the daemon is rootful, or the reverse) |
| Lists capped | `inventory.truncated: true` | `Alert` (warning) above the tables: "Showing the first results only; this host has more than Homelab Control lists." |
| Unknown endpoint id | HTTP 404 `not_found` | Redirect to the first endpoint, or `ErrorState` "This Docker endpoint is no longer configured." |
| Missing scope | HTTP 403 `forbidden` naming `docker.read` | `ErrorState`: "Your account needs the docker.read permission." No retry. |
| Module disabled | HTTP 404 (same body as an unknown route) | Treat as page not found; the nav entry is absent anyway |
| Broker down / busy / audit unavailable | HTTP 503 | `ErrorState` with the `message` from the error body, Try again |
| Legitimately empty | `projects: []` etc. | `EmptyState` per tab: "No Compose projects on this endpoint." No call to action (creating projects is not available yet) |

Never show raw JSON as the primary view. `ResourceInspector` (raw JSON in a side panel) is fine as a secondary
"Details" affordance.

## Screen: Docker overview (`/docker`)

Use the `ContainerManager` HCIS design (Proposed) as the base layout: endpoint header, then tabs. Strip it to
read-only.

**Endpoint switcher (header).** From `/docker/endpoints`. Each endpoint: `label`, a `Badge` for `mode`
("Rootful" / "Rootless"), for rootless also "uid 1000", and engine `version` and `apiVersion` as secondary
text. `configSource: "default"` means no `docker.json` exists and the single endpoint is the system daemon;
say "System Docker (default)" and do not suggest editing anything.

**Tabs** (`Tabs`): Projects · Containers · Images · Volumes · Networks. Each tab is a `DataTable` with a
`FilterBar` (search + facets named below) and a count.

### Projects tab

Fields: `name`, `owner`, `services[]`, `running`/`containers`, `workingDir`, `configFiles[]`, `evidence[]`,
`adoptionRequired`.

- Owner badge wording (exact): `homecontrol` → **"HomeControl"**; `arcane` → **"Arcane"**; `dockhand` →
  **"Dockhand"**; `komodo` → **"Komodo"**; `git` → **"Git"**; `unknown` → **"Unknown owner"**.
- `adoptionRequired: true` → second `Badge`: **"Managed elsewhere"** for arcane/dockhand/komodo, **"Not
  adopted"** for git/unknown. Tooltip: "Homelab Control shows this project but will not change it unless it is
  adopted (adoption is not available yet)."
- State column: "3 of 4 running" with `StatusIndicator` (Healthy when all run, Warning when some, Critical
  when none).
- Row expands, or opens a `DetailPanel`, to show `evidence[]` as a short list under the heading "Why this
  owner". This is how users trust the classification. Show `workingDir` and `configFiles` in mono.
- Facets: owner, state.
- **Not available yet (M12-2):** up/down/restart/pull, edit YAML or `.env`, adopt, delete. No buttons.

### Containers tab

Fields: `name`, `state`, `status`, `health`, `image`, `project`/`service`, `ports[]`, `mounts[]`,
`networks[]`, `created` (Unix seconds).

- State: `StatusPill`. running → Healthy "Running"; restarting → Warning "Restarting"; paused → Notice
  "Paused"; exited/created → Unknown "Stopped"/"Created"; dead → Critical "Dead"; removing → Notice
  "Removing".
- Health (`healthy`/`unhealthy`/`starting`, absent when the image has no healthcheck): `StatusIndicator`;
  show nothing when absent, not "Unknown".
- Ports: render `ip:public→private/proto` (for example `0.0.0.0:8989→8989/tcp`); unpublished ports as
  `8989/tcp`. Link nothing: proxy routes come in a later phase.
- Mounts: bind mounts show `source → destination` (host path, mono); volumes show the volume name linking to
  the Volumes tab; add an "RO" `Badge` when `rw` is false.
- Group-by-project toggle (`SegmentedControl`: "By project" / "Flat") as in the ContainerManager design.
- **Not available yet:** start/stop/restart/remove, logs, stats, exec/terminal. Environment variables and
  commands are intentionally never returned; do not design a field for them.

### Images tab

Fields: `tags[]` (first tag as title, rest as secondary), `id` (show the short form, the first 12 hex digits
after `sha256:`), `size` (bytes; format with the existing `format.ts` helpers), `created`, `containers`
(in-use count), `dangling`.

- "Dangling" `Badge` when `dangling`; "In use by N" when `containers > 0`, "Unused" otherwise.
- **Not available yet:** pull, remove, prune.

### Volumes tab

Fields: `name`, `driver`, `project`, `containers`, `anonymous`, `createdAt`.

- "Anonymous" `Badge` for `anonymous` (long hex names: truncate the middle).
- Size is **not** returned (it needs a slow disk-usage call); do not design a size column.
- **Not available yet:** create, remove, prune, browse contents.

### Networks tab

Fields: `name`, `driver`, `scope`, `internal`, `subnets[]`, `gateways[]`, `project`, `containers`,
`builtin`, `proxyLike`.

- `builtin` (bridge/host/none) → muted "Built-in" `Badge`; sort them last.
- `proxyLike` → `Badge` **"Looks like a proxy network"** (it is a name-based hint, so say "looks like").
- **Not available yet (M12-3):** create, remove, connect, disconnect.

## Screen: Docker onboarding — Detect step (`/docker/onboarding`)

Only the **first step** exists. Design it as step 1 of the stepper the design doc describes (Detect →
Endpoint → Compose storage → Config storage → Data root → IDs → Timezone → Networks → Review). Steps 2–9 are
**not available yet (M12-2)**: show them in the stepper as upcoming, disabled, with "Coming in a later update".
There is no HCIS stepper component yet; propose one through the HCIS process rather than inventing a one-off.

From `/docker/onboarding/detect` (`DockerDetect` inside `detect`):

- **Components** (`CheckList`): Docker Engine (`tools.engine`), Docker CLI (`tools.cli`), Compose plugin
  (`tools.composePlugin`), Rootless extras (`tools.rootlessExtras`, optional, never a failure). Missing
  required items show `installPackages[]` as "Install with your package manager: `docker.io docker-compose-v2`"
  (copyable). Homelab Control does **not** install packages; say so plainly. `installPackages` is empty for
  distributions other than Debian and Ubuntu: then say "Install Docker Engine and the Compose plugin from your
  distribution."
- **Daemons:** `endpoints[]` as in the overview switcher. `unconfiguredRootlessUids[]` (rootless daemons
  running but not configured) → `Alert` (notice): "A rootless Docker daemon is running for uid 1000 but is not
  configured in Homelab Control." Adding endpoints from the UI is **not available yet**.
- **Existing projects:** `projects[]` with the same owner badges as the Projects tab plus `endpoint`. Copy:
  "These stay where they are. Homelab Control will not move them."
- **Suggestions** (`KeyValueList`, each value with a "Suggested" `Badge` and the count): `appdataRoot.path`
  ("used by 7 containers' /config mounts"), `stacksRoot.path` ("parent of 4 Compose projects"), `puid`, `pgid`,
  `umask` ("used by 5 of 6 containers that set it"), `tz`, `hostTimezone` (label "Host timezone"),
  `proxyNetworks[]`. Every suggestion has `confidence: "likely"` at most; never present one as settled. Missing
  suggestion fields mean nothing was found: show "No suggestion", not an error.
- `containersScanned` belongs in small print: "Checked the settings of N containers (only PUID, PGID, TZ and
  UMASK are read)."
- The "Continue" button to step 2 is disabled with "Saving presets is not available yet."

## Screen: Install Docker (`/docker/install`)

M12-2a (implemented, awaiting acceptance). Installs Docker from Docker's apt repository, or the distribution's
packages as the fallback, as two planned and confirmed steps. Field names in these responses are snake_case like
the other plan/apply APIs (`step_up_required`, `expires_at`), not camelCase like the M12-1 views.

| API | Scope | Returns |
|---|---|---|
| `GET /api/v1/docker/install` | `docker.read` | `DockerInstallStatus` |
| `POST /api/v1/docker/install/source/plan` `{source}` | `docker.install` | `DockerInstallSourcePlan` |
| `POST /api/v1/docker/install/source/apply` `{source, token}` | `docker.install` + password re-entry | `DockerInstallOutcome` |
| `POST /api/v1/docker/install/packages/plan` `{source}` | `docker.install` | `DockerInstallPackagesPlan` |
| `POST /api/v1/docker/install/packages/apply` `{source, targets, token, confirm?}` | `docker.install` + password re-entry | `DockerInstallOutcome` |

`source` is `"docker"` (Docker's repository) or `"distro"` (fallback). `docker.install` is not a default scope and
does not include `docker.read`; an installer needs both. The onboarding detect step's "Install" hint links here.

**Status card.** Show `distro` (id, codename, arch), `engine` and `compose` (`docker-ce`, `docker.io` or `none`),
the installed versions, the source state and `shipped_key.fingerprint` grouped in fours (mono). Then one primary
action from `next`:

| `next` | Primary action | Notes |
|---|---|---|
| `none` | none; "Docker and Compose are installed" | If `alternatives` contains `switch-docker`, offer a secondary "Switch to Docker's packages" that starts at the source step |
| `source-docker` | "Add Docker's repository" (source plan, `docker`) | When `source.state` is `matching`, the label is "Refresh package lists"; the plan shows the file as `reuse` |
| `install-docker` | "Install Docker" (packages plan, `docker`) | |
| `switch-docker` | "Switch to Docker's packages" (packages plan, `docker`) | Only reached as an alternative |
| `install-distro` | "Install the distribution's Docker" (source `distro`: refresh, then packages) | Shown when `docker_suite` is false or the operator picks the fallback; also offer it as a secondary action when `alternatives` contains it |
| `blocked` | none | `Alert` (critical) with each `notes[]` line and, for `source.state: "mismatch"`, a table of `source.entries` (file, URIs, suites, components, signed_by) and `source.reasons[]`. Say "HomeControl does not change this file." |

`apt_helper: "disabled"` means the source step cannot write files: show a `Banner` with
`systemctl enable --now homelab-control-apt-apply.socket` (copyable) and the `/etc/homelab-control/apt-apply.enabled`
flag. `candidates[]` and `candidates_note` feed a small "Available versions" table.

**Source plan review** (`OperationPreview`, planned). List `files[]` (`create` or `reuse`, path, mode) with the
deb822 `content` in a mono block, the key fingerprint, the `refresh` command, `effect` and `consequences[]`.
Confirm opens the password re-entry dialog (`step_up_required` is always true), then calls apply with the token.
Count down to `expires_at` (120 s) and offer "Review again" when it lapses (HTTP 409).

**Package plan review.** A table of `changes[]` (action pill, package, old → new version, `release` = the source
it comes from). `removals[]` get their own critical-tone list. When `typed_confirmation` is present (the switch from
`docker.io`), the confirm button stays disabled until the user types it exactly (`switch to docker-ce`), and the
dialog says: the Docker daemon restarts, running containers stop and start again by their restart policies,
images, containers and volumes in `/var/lib/docker` are kept, and there is no automatic rollback. Send `targets`
back unchanged.

**Running.** Apply can take several minutes (the server allows 30). Show an indeterminate `LoadingState` with
"Installing — do not close this page" and the log unit name from the outcome
(`journalctl -u homelab-control-docker-apt.service`). Do not retry automatically.

**Outcome.** `outcome` is `succeeded`, `failed` or `uncertain`; list `steps[]` with a check or cross and `detail`,
`installed[]` versions and `docker_service`. On `uncertain` or HTTP 502 `outcome_unknown`, say the step may or may
not have run and reload the status before offering anything else. Errors: 400 wrong or missing typed confirmation
or a changed target list; 403 missing scope or password re-entry; 409 plan expired, already used, or the host
changed since the plan ("Review again"); 503 broker, journal or audit unavailable.

## Wording and accessibility

- Use "endpoint" in the UI only next to the label; users see "System Docker" or "Rootless (alice)".
- Owner badges and state pills need text, not color alone (HCIS rule). Ports and paths use the mono token.
- Never show socket paths; the API does not return them. Never suggest adding a user to the `docker` group.

## Not available yet (backend not built)

M12-2: onboarding apply and presets, Compose lifecycle, YAML/`.env` editor, adoption, ownership and permission
fixes (Tools → Fix permissions), directory picker API. M12-3: networks manager. M12-4/M12-5: app catalog and
install wizard. M12-6: rootless guided setup. M10: proxy routes for projects. The HCIS designs `PathPicker`,
`SafePermissionsManager` and `OperationPreview` will be needed then; do not wire them to M12-1 data.
