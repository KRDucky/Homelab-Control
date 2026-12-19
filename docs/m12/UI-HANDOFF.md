<!-- SPDX-FileCopyrightText: 2026 The Homelab Control Authors -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# M12 Docker UI handoff (for Claude Design)

The owner asked (2026-12-18) that the Docker web UI be designed and built separately ("I will let claude design
handle that"), with hints left here so the screens match the backend. This file is that brief. It covers what
**exists now (M12-1, read-only)** and marks every later feature as **not available yet**. Do not build controls for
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

Design it as step 1 of the stepper the design doc describes (Detect → Endpoint → Compose storage → Config
storage → Data root → IDs → Timezone → Networks → Review). Steps 2–9 are backed by M12-2 (next section); the
Endpoint step has only "System Docker" until M12-6.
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
- "Continue" goes to the presets steps below (M12-2). Pre-fill them from the suggestions, never silently.

## Screen: Docker onboarding — presets, review and apply (M12-2, `/docker/onboarding`)

Backend added in M12-2 part 1 (development and isolated testing, not owner-accepted). Contract:
`/docker/presets`, `/docker/onboarding/plan`, `/docker/onboarding/apply`, schemas `DockerPresets`, `PathRef`,
`OnboardingDirReport`.

| API | Scope | Notes |
|---|---|---|
| `GET /api/v1/docker/presets` | `docker.read` | `{configured:false}` until an apply succeeded; then `presets`, `updatedAt`, `updatedBy` |
| `POST /api/v1/docker/onboarding/plan` | `docker.configure` | Body `{presets}`. Read-only. Returns normalised presets, `roles[]`, `plan`, `dataTree`, `network`, `notes[]` |
| `POST /api/v1/docker/onboarding/apply` | `docker.configure` | Body `{presets, token}` with exactly the presets returned by plan. No password re-entry (reversible) |

`docker.configure` is new and **not a default scope**; an administrator grants it. The ownership helper is opt-in:
when `plan.helper` is `disabled`, show `Alert` (notice) with `plan.reason` and the command
`sudo systemctl enable --now homelab-control-files-perms.socket` (copyable). Do not offer Apply.

**Steps** (stepper from the Detect step; Endpoint stays fixed to "System Docker" — rootless endpoints are M12-6):

1. *Compose storage* → `stacksRoot`, *Config storage* → `appdataRoot`, *Data root* → `dataRoot` (optional) plus
   checkbox `createDataTree` ("Create the standard torrents/usenet/media folders"), *Extra roots* → up to 8
   `{name, root, path}`. Every path is chosen with the directory picker below; the browser never types a host path.
2. *IDs* → `identity.uid`, `identity.gid` (both ≥ 1; 0 is refused), `umask` (default `002`), optional
   `supplementalGroups[]`. Pre-fill from Detect's `puid`/`pgid` suggestion with a "Suggested" badge. A privileged
   group (docker, sudo, adm, wheel, …) is refused by the server with a sentence; show it under the field.
3. *Timezone* → IANA name; pre-fill with `hostTimezone`.
4. *Networks* → `network` (default `default`) and `restart` (`unless-stopped` default; `no`, `always`,
   `on-failure`). Copy under the network field: "Saved as the default for new apps. Homelab Control does not
   create Docker networks yet." (Network creation is **not available yet**: deferred to the M12-3 networks
   manager / the Docker write helper.)
5. *Review* = response of plan. `OperationPreview` with one row per `plan.dirs[i]` labelled by `roles[i]`
   (`stacks`, `appdata`, `data`, `data-tree`, `extra:<name>`): path (`root` label + `path`, mono), state pill
   **Will create** (`!exists`, with `missing` components), **Exists, matches** (`matches`), **Exists, left as is**
   (exists but owner/mode differ: "Existing folders are never changed here. Use Tools → Fix permissions."),
   **Refused** (`refused` code → sentence, below). Planned owner `uid:gid` and mode (0750 config, 2775 data).
   `dataTree.checked && !dataTree.sameFilesystem` → `Alert` (warning): "torrents, usenet and media are on
   different filesystems, so hardlinks and instant moves will not work." `notes[]` as small print.
6. *Apply* (enabled only when `plan.ready && plan.token`). Send `{presets: plan.presets, token: plan.token}`.
   `outcome: succeeded` + `presetsSaved: true` → success state, link to Tools → Fix permissions.
   `failed` → list `dirs[]` with `failed: true`; presets were **not** saved; offer "Review again".
   409 `conflict` → "Something changed since the review. Review again." (re-run plan). 409 `busy` → retry later.

Refusal codes (shared with Fix permissions): `protected_path` "This is a system folder.", `contains_protected_path`
"This folder contains a system folder.", `symlink` "This is a link; choose the real folder.", `not_directory`,
`not_found`, `unknown_root`, `bad_path`, `unreadable`, `special_file`, `too_many_entries` ("More than 250 000
entries; choose a smaller folder."), `changed_since_plan` ("Changed since the review.").

## Directory picker (`PathPicker`, M12-2)

| API | Scope |
|---|---|
| `GET /api/v1/docker/paths/roots` | `docker.configure` |
| `GET /api/v1/docker/paths/entries?root=<id>&path=<rel>` | `docker.configure` |

Roots are the file manager roots (`/etc/homelab-control/files.json`) by id and label; host paths are never
returned. `entries` lists **directories only** (no files, no symlinks), each with `{root, path}` to send back and
`info {name, owner "uid:gid", mode, empty (true/false/null = unknown), device "major:minor", freeBytes}` plus
`selectable` (false inside the saved stacks root: "Inside the Compose folder"). `self` describes the folder
being listed; `omitted` > 0 → "N more folders not shown". 403 → "Homelab Control cannot read this folder." Use
the HCIS **`PathPicker`** design: breadcrumb from `path`, owner/mode as mono meta, a "Same disk as data" hint
from `device`. Creating folders from the picker is **not available**; folders are created by onboarding apply.

## Screen: Tools → Fix permissions (`/tools/permissions`, M12-2)

| API | Scope | Notes |
|---|---|---|
| `GET /api/v1/tools/permissions/profiles` | `files.read` | `profiles[]`, `presetsConfigured`, `protectedPaths[]` (refused with everything inside), `protectedParents[]` (refused themselves only) |
| `POST /api/v1/tools/permissions/check` | `files.read` | Body `{profile, projects?, subfolders?, custom?}` → `{profile, targets[], report}` (read-only) |
| `POST /api/v1/files/permissions/plan` | `files.write` | Body `{targets, acknowledgeRootOwner?}` → plan with `token`, `expect[]` |
| `POST /api/v1/files/permissions/apply` | `files.write` + **password re-entry** | Body `{targets (with expect[i]), acknowledgeRootOwner?, token}` |

Use the HCIS **`SafePermissionsManager`** and **`OperationPreview`** designs. Flow per profile:

1. Pick a profile card: **Docker-safe** (default; appdata 0750/0640 and data 2775/0664, owner = identity
   preset, `.env` and `homecontrol.json` kept private), **Container config folder** (`projects[]`: names of
   folders under appdata, e.g. a folder a container created as root:root), **Media/data tree** (`subfolders[]`
   under the data root, empty = whole data root), **Custom** (one `FilesPermsTarget` chosen with the directory
   picker; modes typed as octal with live validation: 777/666, set-user-ID and o+w are refused). When
   `presetsConfigured` is false, the first three show "Finish Docker onboarding first" and check answers 409
   `onboarding_required`.
2. **Check** (read-only): per target show `owner`/`mode` before, `entries`, `match`, `change`, `bytes`,
   `skipped` by reason (symlink, other_owner — "owned by another user, left alone", mount_point, private_file,
   special_file, protected_path, too_deep), `mountPoints`, and `groups[]` (first-level folders, e.g. one row per
   app) as an expandable table. `refused` → sentence above, no Fix button.
3. **Review** = `files/permissions/plan` with the check's `targets` unchanged. `ready && token` enables
   "Fix N entries". Show consequences: "Changes owner and permissions of N entries. There is no undo; the
   previous owner and mode of the selected folder are shown above." UID or GID 0 requires a typed confirmation
   that sends `acknowledgeRootOwner: "root"`.
4. **Apply**: password re-entry (`/auth/step-up`, existing `StepUpDialog`), then apply with `targets[i].expect =
   plan.expect[i]` and the token. Result: `changed`, `failed`, `partial`, up to 20 `failedPaths`. `partial` →
   `Alert` (warning) "Some entries were changed before the error. Nothing was rolled back." Then offer
   "Check again".

Stopping containers during a fix, per-app identities (`user:`/PUID per service), progress reporting and
cancelling a running fix are **not available yet**.

## M12-2 part 2: Compose lifecycle, adoption, editor (backend on branch `feat/m12-2-compose-lifecycle`, not accepted)

Contract: OpenAPI paths `/docker/endpoints/{id}/projects/{project}/…`, schemas `Compose*`. Design:
[`M12-2-COMPOSE-LIFECYCLE.md`](M12-2-COMPOSE-LIFECYCLE.md). Scopes `docker.operate`, `docker.configure`,
`docker.destroy` are not default; hide each control when the session lacks its scope.

- **Project row / detail.** Inventory projects now carry `adopted` and `adoptionChanged`. Show the owner badge
  plus: "Managed by HomeControl", "Adopted" or "Adopted — files changed" (warning), or "Managed by <owner>".
  `adoptionRequired: true` disables lifecycle and edit controls with the reason from `writeBlock`/`refused`.
- **Lifecycle.** Buttons Start, Stop, Restart, Up (apply changes), Pull images, Recreate (per service, from
  `services`), Down. Every click calls `/lifecycle/plan` first and opens `OperationPreview` with
  `review.commands` (mono), `review.consequences`, `risk`. When `step_up_required` the confirm step asks for the
  password (`POST /auth/step-up`) before `/lifecycle/apply` with the same body plus `token`. Show `run.steps[].output`
  (already masked) in a collapsible log and `run.observed` as "N of M running". Pull and Up can take minutes:
  show progress text, not a spinner alone; the request stays open up to ~12 minutes.
- **Down with volumes.** Separate, destructive action (not a checkbox on Down), only with `docker.destroy`. The
  preview lists `review.volumes` one per line and asks to type `review.confirmText` (the project name);
  the confirm button stays disabled until it matches. `/destroy/apply` body is `{token, confirm}`.
- **Adoption.** "Adopt project" on foreign projects: `/adopt/plan` shows `review.adoptFiles` (path, sha256
  short, size) and the consequences (another manager may overwrite; Git pull may overwrite). `review.reAdoption`
  means "accept the changed files" — show `project.adoption.changed`.
- **Editor.** `GET /source` gives `files[]` (path, content, sha256) and `env.entries[]` (keys only, never values).
  Compose files: a code editor (mono, line numbers); Save → `/edit/plan` `{file, base: sha256, content}` → show
  `review.diff` (unified diff) and `review.validation` (`message` on failure, `warnings[]`, e.g. LinuxServer.io
  init/entrypoint) → `/edit/apply` with the same body plus `token`. `.env`: a key/value table where values show
  `••••`; "Reveal" calls `/env/reveal` (step-up, one value, do not cache it); edits send `set`/`unset` for the
  changed keys only, and the review lists `envChanges` (key + added/changed/removed), never values.
  Multi-line entries (`multiline: true`) are read-only. A `409`/`conflict: true` means the file changed: offer
  "Reload" and keep the user's text in a scratch area.
- **Errors.** `refused` is operator text; show it as is. `outcome: uncertain` → "The result is unknown; check the
  project before trying again." The helper disabled (`503`) → explain enabling
  `homelab-control-docker-compose.socket`.

## Wording and accessibility

- Use "endpoint" in the UI only next to the label; users see "System Docker" or "Rootless (alice)".
- Owner badges and state pills need text, not color alone (HCIS rule). Ports and paths use the mono token.
- Never show socket paths; the API does not return them. Never suggest adding a user to the `docker` group.

## Not available yet (backend not built)

M12-2a: Docker installation. M12-3: networks manager and proxy-network creation during onboarding.
M12-4/M12-5: app catalog and install wizard. M12-6: rootless guided setup. M10: proxy routes for projects.
