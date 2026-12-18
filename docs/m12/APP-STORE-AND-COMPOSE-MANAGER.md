<!-- SPDX-FileCopyrightText: 2026 The Homelab Control Authors -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# M12: Docker Compose manager, networks and container app store (design)

**Status:** design, not implemented. Owner decisions of 2026-12-18 in
[`../m2/OWNER-DECISIONS.md`](../m2/OWNER-DECISIONS.md) ("HomeControl manages Docker Compose itself").
Proposed ADR: [`../adr/0017-compose-manager-and-app-catalog.md`](../adr/0017-compose-manager-and-app-catalog.md).
Nothing here authorizes a Docker write. Each write below gets its own ADR 0011 review before it is built.

## What the owner decided

| Topic | Decision (2026-12-18) |
|---|---|
| Who manages Docker | HomeControl is the Docker manager. Arcane, Dockhand and Komodo may run on the same host; HomeControl does not step aside for them. |
| Daemon | Rootful (`/var/run/docker.sock`) by default; a guided rootless setup is an option. |
| App store | A catalog of HomeControl's own templates, imported third-party template sources where licenses allow it, link-only listings where they do not, and a scheduled job that rebuilds a signed index. |
| Timing | Owner left it to the implementer: M12 starts now, before the M10 proxy write slices (reason below). |

**Why M12 before M10 writes.** The hard part of M10 is configuration provenance: who owns a Compose file and
whether a write will be overwritten. Stacks HomeControl creates have a known owner, so proxy labels, the
proxy network and redeploy become one planned operation. M10 read-only work can continue in parallel.

## Ownership and other managers

Every Compose project gets an **owner** from evidence, never from a guess:

| Owner | Evidence | HomeControl may |
|---|---|---|
| `homecontrol` | Project directory under the HomeControl stacks root and a `homecontrol.json` record that HomeControl wrote | Read, edit, lifecycle, delete (with confirmations) |
| `arcane`, `dockhand`, `komodo` | Project directory under that manager's configured root, or the manager's API lists it | Read; lifecycle and edits only after **adoption** |
| `git` | Project directory is a Git work tree with a remote | Read; adoption warns that the next pull may overwrite edits |
| `unknown` | Compose labels only (`com.docker.compose.project`, `…working_dir`, `…config_files`) | Read; adoption only |

**Adoption** is an explicit, audited plan: HomeControl records the project directory, file set and content hashes,
and from then on treats the project as its own. It never moves or rewrites files during adoption. If another
manager writes the files later, the hash check fails and HomeControl refuses to write until the operator
re-adopts. HomeControl does not call another manager's API to do its own work; the existing
`arcanediscovery` client stays as an optional read connection.

## Daemon access

- `hc-api` never joins the `docker` group and never opens a Docker socket. All Docker access goes through a
  broker operation (ADR 0001/0008). The Engine API is used with stdlib `net/http` over the Unix socket
  (D-11 Docker entry), and Compose lifecycle with closed `docker compose` argv templates.
- **Implemented for reads (M12-1):** the broker's `docker.*` read ops ask the opt-in `hc-docker-probe` helper,
  which alone opens Docker sockets ([M12-1 notes](M12-1-READ-ONLY-DOCKER.md), ADR 0008 Amendment 22).
- **Rootful (default):** the broker (through the helper) talks to `/var/run/docker.sock`. Access to it is root-equivalent; the
  operations are a closed list, never a pass-through of Engine API paths or CLI arguments.
- **Rootless (option):** a guided setup that checks `docker-ce-rootless-extras` / `rootlesskit` and subuid ranges,
  installs `docker-ce-rootless-extras` from Docker's repository (see [Installing Docker](#installing-docker); no
  `curl | sh`), and runs `dockerd-rootless-setuptool.sh install` for a chosen user. The broker then uses
  `/run/user/<uid>/docker.sock` for that user. The existing `hc-docker-metadata` rootless reader stays.
- One host may have both; each is a separate **endpoint** with its own label, and the UI always shows which
  endpoint a project runs on.

## Installing Docker

The owner decided (2026-12-18): "add the docker apt repo as the primary source." Docker's own apt repository is
the primary source for Docker Engine and Compose; the distribution's packages are the fallback.

**Repository, verified 2026-12-18.**

| Item | Value |
|---|---|
| URL | `https://download.docker.com/linux/debian` and `https://download.docker.com/linux/ubuntu` |
| Suite | The host's `VERSION_CODENAME` (verified present: Debian 13 `trixie`; Ubuntu 26.04 `resolute`, 24.04 `noble`, and the interim release 26.10 `stonking`) |
| Component | `stable` only |
| Signing key | `9DC8 5822 9FC7 DD38 854A E2D8 8D81 803C 0EBF CD88` ("Docker Release (CE deb)"), signing subkey `D330 6A01 8370 199E 527A E799 7EA0 A9C3 F273 FCD8`; the same key file for Debian and Ubuntu (SHA-256 `1500c1f5…b3a570`); both suites' `InRelease` checked with `gpgv`: good signature |
| Packages | `docker-ce`, `docker-ce-cli`, `containerd.io`, `docker-buildx-plugin`, `docker-compose-plugin`; `docker-ce-rootless-extras` for rootless endpoints |

**How it is added.**
- The key ships inside the HomeControl package (`/usr/share/homelab-control/keys/docker.asc`); nothing is
  downloaded to decide trust. The plan checks the shipped key's fingerprint against the pinned value before it
  writes anything.
- The plan writes `/etc/apt/keyrings/docker.asc` and one deb822 file, `/etc/apt/sources.list.d/docker.sources`,
  with `Signed-By:` pointing at that keyring only (no global trust, no `trusted=yes`), then runs
  `apt-get update` and installs the packages above through closed argv templates. apt's own signature checks stay
  on throughout.
- An existing `docker.sources` or `docker.list` with the same URL and key is reused; one with another key or URL
  stops the plan and is shown, never overwritten.
- Reference host: the owner's MediaMouse (Ubuntu 26.10) already runs Docker CE from this repository with exactly
  this layout (`docker.sources`, `Signed-By: /etc/apt/keyrings/docker.asc`, a byte-identical key; checked
  read-only 2026-12-18), so the install plan there is "already installed, source reused, no change".

**Conflicting distribution packages.** Docker's packages conflict with `docker.io`, `docker-doc`,
`docker-compose`, `docker-compose-v2`, `podman-docker`, `containerd` and `runc`. When any is installed, the plan
lists them and the switch needs a typed confirmation: the daemon restarts, so running containers stop and are
started again by their restart policies. Images, containers and volumes under `/var/lib/docker` are kept; the plan
says so and does not claim a rollback.

**Fallback.** If Docker's repository has no suite for the host's release (a new release before Docker publishes
it), or the operator chooses it, the plan installs the distribution packages instead (`docker.io` and the
distribution's Compose v2 package). Onboarding shows which source is in use.

**Authorization.** This is HomeControl's first package write and its first third-party repository. It is limited
to this repository, this key and these packages, uses the ADR 0014 transaction rules (plan bound to the source,
key fingerprint and candidate versions, revalidated before apply) and enrolls Docker's repository as the first
owner-approved source under ADR 0015. No other package or repository is authorized by it.

## GPU drivers and GPU containers

The owner asked (2026-12-18): "add a gpu driver installer that also handles docker stuff i.e cuda/amd/intel docker
stuff and if they have a gpu for stuff like encodes/ai etc factor that into the compose stuff."

### Detect (read-only)

- GPUs from sysfs and PCI IDs (vendor, model, PCI address), their `/dev/dri/by-path` card and render nodes, `/dev/kfd`
  for AMD compute, the loaded kernel driver (`nvidia`, `amdgpu`, `i915`, `xe`), and the host groups that own the nodes
  (`video`, `render`).
- NVIDIA: driver version (`nvidia-smi`), whether the Container Toolkit is installed and whether Docker has the
  `nvidia` runtime or CDI specs.
- Secure Boot state, because unsigned kernel modules will not load under it.
- Reference host (MediaMouse, read-only 2026-12-18): NVIDIA RTX 5060 Ti on Ubuntu's `nvidia-driver-620-server-open`,
  NVIDIA Container Toolkit 1.20.2 from NVIDIA's repository, `nvidia` runtime in `/etc/docker/daemon.json` next to a
  custom `data-root` and address pools, plus an AMD Radeon iGPU on Mesa VA-API. Detection must handle two GPU vendors
  on one host.

### Install plans (writes, each planned and confirmed)

| Vendor | Host driver | Container support | Source |
|---|---|---|---|
| NVIDIA | Distribution driver: Ubuntu's recommended `nvidia-driver-<ver>[-server][-open]` with its signed, precompiled kernel modules; Debian's `nvidia-driver` from `non-free` (offers to enable `contrib non-free non-free-firmware` through the existing APT settings feature) | `nvidia-container-toolkit`, then `nvidia-ctk runtime configure --runtime=docker`, which **merges** `daemon.json` (existing keys such as `data-root` are kept; verified in VM tests), and CDI specs (`nvidia-ctk cdi generate`) | Driver: distribution archive. Toolkit: NVIDIA's repository (below) |
| AMD | In-kernel `amdgpu`; firmware (`linux-firmware`, Debian `firmware-amd-graphics`) | None needed on the host: ROCm and VA-API libraries come in the image; containers get `/dev/dri` and, for compute, `/dev/kfd` | Distribution archive only |
| Intel | In-kernel `i915`/`xe`; firmware (`linux-firmware`, Debian `firmware-misc-nonfree`) | None needed on the host: VA-API/QSV and oneAPI libraries come in the image; containers get `/dev/dri` | Distribution archive only |

Optional host tools (`mesa-va-drivers`, `intel-media-va-driver-non-free`, `vainfo`, `rocm-smi`) come from the
distribution, for the check step only.

**NVIDIA Container Toolkit repository** (verified 2026-12-18): `https://nvidia.github.io/libnvidia-container/stable/deb/$(ARCH)`
(one flat repository for every Debian/Ubuntu release), key fingerprint `C95B 321B 61E8 8C18 09C4 F759 DDCA E044 F796 ECB0`
("NVIDIA CORPORATION (Open Source Projects)"), `InRelease` good signature; the reference host's installed keyring has
the same fingerprint. Added like Docker's: key shipped in the HomeControl package and pinned, one source file with
its own `Signed-By`, `stable` only (never `experimental`), packages `nvidia-container-toolkit` and its
`libnvidia-container` dependencies only. An existing `nvidia-container-toolkit.list` with this URL and key is reused.

**Vendor repository rule** (owner, 2026-12-18): "the nvidia repo is fine. if proper support requires the
manufacturer repo, add it." The distribution's packages come first; a manufacturer's repository is added when the
distribution cannot properly support the hardware or the feature. The decision is data, not guesswork: a reviewed
table maps each GPU generation to the minimum driver branch it needs, and the plan compares that with the
distribution's candidate version. Each manufacturer repository is verified, pinned and shipped like Docker's.

| Case | Distribution candidate (2026-12-18) | Result |
|---|---|---|
| NVIDIA driver, Ubuntu 26.04 / 26.10 | `nvidia-driver-595` … `615` (`-open`, `-server`) on 26.04; `620` on 26.10 | Distribution driver |
| NVIDIA driver, Debian 13 | `nvidia-driver` 550.163 (`trixie` and `trixie-backports`); RTX 50-series (Blackwell) needs ≥ 570 open modules | **NVIDIA CUDA repository** when the GPU needs a newer branch than Debian has: `https://developer.download.nvidia.com/compute/cuda/repos/debian13/x86_64/`, key from NVIDIA's `cuda-keyring` package, fingerprint `0218 2E60 104F CDC2 6EAE 1B85 97A5 D4CB 8793 F200` ("Kitmaker (Debian 13 Trixie)"), `InRelease` good signature; driver packages only (`nvidia-open` 620.70.10 offered), never the CUDA toolkit. NVIDIA uses a different key per distribution; each is pinned separately |
| NVIDIA containers, all | Not packaged by Debian or Ubuntu | NVIDIA Container Toolkit repository (above) |
| AMD and Intel, containers | In-kernel drivers and distribution firmware suffice | No vendor repository |

AMD's ROCm and Intel's graphics repositories published only for Ubuntu 24.04 on 2026-12-18. If a future GPU needs
them on a supported release, they are added under this rule with a verified key in the pull request that needs
them.

**Plan rules.**
- Driver changes need a reboot. The plan says so and offers the existing host reboot operation; it never reboots on
  its own. Under Secure Boot, a driver without signed modules is refused with the reason (Ubuntu's precompiled
  NVIDIA modules are signed; Debian's DKMS build needs MOK enrollment, which HomeControl does not automate).
- Registering the NVIDIA runtime restarts Docker; running containers stop and restart by policy (typed
  confirmation, as for the Docker install).
- **Check** after apply: `nvidia-smi` on the host, `vainfo` for VA-API, and an optional, operator-confirmed test
  container (pulls a small image) that lists the GPU.

### GPUs in templates and the wizard

- **Template field** `gpu`: `none`, `optional` or `required`, with `uses`: `transcode` (NVENC/NVDEC, VA-API, QSV)
  and/or `compute` (CUDA, ROCm, oneAPI), and the vendors the image supports (with image variants such as `:rocm`).
- **Matching** (CI translators and host matcher): `runtime: nvidia`, `deploy.resources.reservations.devices`
  with `driver: nvidia`, `NVIDIA_VISIBLE_DEVICES`/`NVIDIA_DRIVER_CAPABILITIES`, Unraid `--runtime=nvidia` or
  `--gpus` in `ExtraParams`, `/dev/dri` and `/dev/kfd` device entries, LinuxServer.io `devices`; known families
  (Jellyfin, Plex, Emby, Tdarr, Immich machine learning, Frigate, Ollama, ComfyUI, Stable Diffusion UIs) are
  marked in the reviewed family table.
- **GPU preset** (set in onboarding, changeable): the default device for transcoding and for compute. With two
  GPUs, onboarding suggests the iGPU for transcoding and the discrete GPU for compute; the operator decides.
- **Wizard GPU step** (shown when the host has a GPU and the app uses one): choose the device per app. Compose output:
  - NVIDIA: `deploy.resources.reservations.devices: [{driver: nvidia, device_ids: [<GPU UUID>], capabilities:
    [gpu, compute, video, utility]}]` (capabilities trimmed to what the app uses) and
    `NVIDIA_DRIVER_CAPABILITIES` to match.
  - Intel and AMD transcoding: `devices: [/dev/dri/by-path/<card>-render:/dev/dri/renderD128]` and `group_add`
    with the host's `render` and `video` GIDs, resolved by name.
  - AMD compute: also `/dev/kfd`, and the image's ROCm variant when the template lists one.
  - The app's in-app setting to enable hardware acceleration is listed in the install result (for example
    Jellyfin's transcoding page), like the uniform data paths.
- A `required` GPU app on a host without a usable GPU is shown but cannot be installed, with the reason.

## Views and operations

Read operations (scope `docker.read`) are listed first; each write is a separate plan → confirm → execute
operation (ADR 0011) with audit and an operation lock per project.

| Object | Read | Writes (each needs its own review) | Destructive confirmation |
|---|---|---|---|
| Projects | List, owner, services, state, health, files, published ports | Create (wizard), edit YAML and `.env`, up, down, restart, pull, update, adopt, delete | `down -v` and delete with volumes: type the project name; lists every named volume that will be deleted |
| Containers | List, state, health, ports, mounts, logs, stats | Start, stop, restart, remove | Remove of a running container or one with anonymous volumes |
| Images | List, size, in use, dangling | Pull, remove, prune | Prune `-a`: lists images not used by any container |
| Volumes | List, size, users | Create, remove, prune | Always: volume data is deleted; named volumes listed |
| Networks | List, driver, subnet, attached containers | Create (bridge/macvlan/ipvlan), remove, connect, disconnect | Remove or disconnect of a network with attached containers |

Rules taken from the Docker guardrail guidance: no unscoped sweeps without a listed preview
(`system prune`, `container prune`, `network prune`); `down` without `-v` is the default and is never
upgraded silently; every destructive plan names exactly what is lost.

Validation uses `docker compose config --quiet` (never the plain form, which prints interpolated secrets),
run by the broker in the project directory.

## Networks manager

- Bridge networks with an optional subnet and gateway, checked against host routes and other Docker networks.
- macvlan and ipvlan with a parent interface from the M11 network inventory; warns that the host cannot reach
  macvlan containers without a shim.
- A **shared proxy network** (default name `proxy`) that the wizard and M10 attach to when an app is exposed
  through a reverse proxy.
- Connect and disconnect running containers; for HomeControl-owned projects the change is also written to the
  Compose file so the next `up` keeps it.

## App store

### Sources and tiers

| Tier | What HomeControl does | Examples |
|---|---|---|
| **Curated** | Ships HomeControl's own templates in `catalog/templates/`, reviewed in pull requests | Core homelab apps |
| **Imported** | Converts a source's templates into HomeControl's template format in the index; each entry keeps its source, upstream path, upstream commit and license | Sources whose license allows redistribution |
| **Linked** | Shows name, description and a link only; nothing is copied | Lists without templates, or sources whose license forbids redistribution |
| **User** | A source URL the operator adds on their own host; never in the shared index | Private template repos |

The full source list, with format, entry point and license for each, is in
[`../../catalog/sources.json`](../../catalog/sources.json) and summarized under
[Source list](#source-list) below.

### Catalog index service

```
GitHub Actions (scheduled weekly + manual)
  catalog/sync  ─ fetch each enabled source at a pinned commit or release
                ─ parse (JSON / unRAID XML / Compose YAML / Portainer v2/v3) in the build tool
                ─ normalize to schemas/catalog/v1.json, lint, de-duplicate by image
                ─ write catalog-index.json + SHA-256 + signature
                ─ open a pull request with the diff (new, changed, removed apps)
Release / catalog channel
  catalog-index.json (signed)
Host
  hc-catalog-fetch.timer → downloads the index, verifies signature and schema,
                           stores it in /var/lib/homelab-control/catalog/
```

- The sync job runs in CI, not on every host. Hosts download one signed file. This keeps YAML and XML
  parsing out of `hc-api`, keeps the Go code stdlib-only (ADR 0006), and lets license review happen in one place.
- Upstream changes arrive as a pull request, so a human sees each new or changed template before it is
  published. Removed upstream entries are marked `withdrawn`, not deleted, so installed apps keep their history.
- Hosts can pin the index (stay on a reviewed version) and work offline with the last good index.
- **User sources** are fetched by the same normalizer on the host, run as an unprivileged, network-only
  helper; their entries carry `tier: user` and the same lint.

### Normalized template (`schemas/catalog/v1.json`, proposed)

Key fields: `id`, `name`, `description`, `categories`, `icon`, `homepage`, `source` (id, upstream path, commit,
license), `services[]` with `image` (registry, repository, tag and, after review, digest), `ports[]` (container
port, protocol, suggested host port, `web: true` for the UI port), `volumes[]` (container path, purpose: config,
data, media, downloads, and `preset` for the host root it maps to), `env[]` (name, default, `secret: true`, `generate: password|hex`, and `preset` when the variable matches a
host preset, see below), `identity`
(the `containeridentity` manifest block: `env` PUID/PGID, `runtime-user` or `fixed`), `devices[]`,
`capabilities[]`, `network` (`bridge`, `host`), `healthcheck`, `proxy` (web port, path, WebSocket),
`platforms` (amd64, arm64), and `risk` flags set by the linter.

### Docker onboarding

The owner asked (2026-12-18) that the presets be "part of the docker onboarding. defining the container config
storage location, user and group IDs, location of the compose file storage, etc." Onboarding is the first-run
Docker setup. It defines the presets below, and the app store wizard and new-project flow require it to be done.
It can be re-run later from settings; re-running changes presets only (see Presets).

Like the install wizard it is an API flow (detect → draft → plan → confirm → apply → verify); the screens are built
separately.

1. **Detect (read-only).**
   - Docker Engine and the Compose v2 plugin installed and running; rootful and rootless sockets.
   - Existing Compose projects and their owners (Arcane, Dockhand, Komodo, Git, unknown), offered for adoption
     later, never moved.
   - Existing conventions, as **suggestions only**: the common parent of running containers' bind mounts (for
     `appdataRoot` and `stacksRoot`), the most used `PUID`/`PGID`/`TZ` values, existing networks named like a proxy
     network.
   - The host timezone.
   - If Docker or the Compose plugin is missing, onboarding offers an install plan from Docker's repository (see
     [Installing Docker](#installing-docker)), with the distribution packages as the fallback. If the distribution's
     `docker.io` is installed, it offers the switch to Docker's packages as a separate, optional plan.
2. **Endpoint:** rootful (default) or a rootless endpoint (M12-6).
3. **Compose file storage (`stacksRoot`):** where HomeControl writes `compose.yaml`, `.env` (0600) and
   `homecontrol.json` for each project, one directory per project. HomeControl ownership is evidence-based on this
   root.
4. **Container config storage (`appdataRoot`):** per-app config directories, `<appdataRoot>/<project>/<service>`.
   May equal or sit beside `stacksRoot`; both must be under the file manager's configured roots, on a local
   filesystem, and not inside another manager's project directory.
5. **Data root (`dataRoot`) and extra roots:** one host directory for media and downloads, laid out as in
   [Uniform data layout](#uniform-data-layout); onboarding offers to create the standard subfolders and checks that
   they are on one filesystem. Optional extra named roots (backups, documents, photos) for apps outside that layout.
6. **User and group IDs (`identity`):** choose an existing host user and group (listed read-only) or enter IDs,
   plus UMASK and supplemental groups, saved as a `containeridentity` profile. UID/GID 0 and privileged groups are
   refused as today. Onboarding does not create users or groups (user and group management is out of scope).
7. **Timezone:** the host timezone by default, or another IANA zone for containers only.
8. **Networks and defaults:** create the shared `proxy` network (optional), restart policy, and M10 proxy
   defaults when a proxy is configured.
9. **Review → confirm → apply → verify.** The plan lists every directory to create, with owner and mode, the network
   to create and the preset values. Apply creates only missing directories (never changes an existing directory's
   owner or mode, never follows symlinks), creates the network, saves the presets, and then verifies each
   directory's owner and mode and the network's existence.

**Ownership and permissions.** The owner decided (2026-12-18): "Let HomeControl run Chown and Chmod now that it is
handling Docker locally". This replaces the old rule in `docs/dev/CONTAINER-IDENTITY.md` that HomeControl only
proposes ownership changes. See [Ownership and permission fixes](#ownership-and-permission-fixes).

### Ownership and permission fixes

The owner decided (2026-12-18): "Let HomeControl run Chown and Chmod now that it is handling Docker locally", and
"it is a server manager after all". Changing owner, group and mode is therefore a general **file manager**
operation, not a Docker-only one, and the Docker flows use it.

**Operation.** `files.permissions.plan/apply`, a broker write (changing ownership needs root) under ADR 0011
plan → confirm → execute, audited. Scope `files.write`; the Docker flows may also run it with `docker.configure`
on Docker storage (preset roots and bind-mount sources of HomeControl-owned or adopted projects).

**Where.** Any path inside the file manager's configured roots (`/etc/homelab-control/files.json`). Those roots
already refuse `/`, `/etc`, `/root`, `/proc`, `/sys` and `/home`, so the administrator decides how much of the
server the file manager covers. Docker onboarding adds its chosen roots to that configuration as part of its plan.

**Where it is offered.**
- The file manager: owner, group and mode on any entry, optionally recursive.
- Onboarding apply: owner and mode of the directories it creates (identity preset; mode `2775` for shared media
  folders so the group carries over, `0750` for app config).
- The install wizard and project view: each bind mount's ownership is compared with the app's identity preset (the
  `containeridentity` volume checks, now backed by the broker's host inspector) and a **Fix permissions** plan is
  offered when they differ.

**How.**
- Standard tools through closed broker argv templates: `chown --no-dereference --preserve-root` and
  `chmod --preserve-root`, with `-R` only when the plan says recursive. Symlinks are never followed.
- The plan scans first and shows the target owner, group and mode; how many entries already match and how many
  will change; total size; mount points inside the tree (a recursive plan does not cross one unless the operator
  acknowledges it); and the current owner of the top directory. Entries that already match are skipped.
- Large trees run as a cancellable job with progress; the result reports changed, skipped and failed counts. A
  cancelled or failed run is reported as partial. There is no rollback; the plan's scan record keeps the previous
  owner and mode of the top-level entries so a new plan can restore them.
- Setting UID or GID 0 is allowed in the file manager (it is a server manager), with a typed acknowledgement.
  Container identity presets still refuse UID/GID 0 and privileged groups.

#### Tools → Fix permissions

The owner asked (2026-12-18) for "a utility option under tools to "fix permissions" on storage locations like
container configs or media like how unraid can fix permissions (docker safe perms etc)". It is a guided front end
to `files.permissions.plan/apply` with ready-made profiles. Every run starts with **Check** (a read-only scan
report: what is wrong, how many entries, which apps are affected); **Fix** turns the same selection into a plan.

Common cause: Docker creates a missing bind-mount source directory as `root:root` when a container starts, so an
app running as its PUID:PGID cannot write its own config. The default profile fixes config folders as well as
shared storage (owner, 2026-12-18: "it should fix the permissions/owner on config folders too").

| Profile | Targets | Owner and mode | Skips |
|---|---|---|---|
| **Docker-safe** (default) | Config folders of every HomeControl-owned or adopted project, plus `dataRoot` and extra roots | Config: per service, the identity that service runs as (its PUID/PGID or `user:`), directories `0750`, files `0640`. Shared storage: identity preset UID:GID, directories `2775`, files `664` | Services whose identity is `fixed` or unknown (reported, not changed); subtrees deliberately owned by another **non-root** UID the image uses (for example a database's own user); `.env` (stays `0600`) and `homecontrol.json` |
| **Container config only** | Config folders of selected projects | As Docker-safe config | As Docker-safe |
| **Media and downloads only** | The uniform `/data` tree, or chosen subfolders | As Docker-safe shared storage | Config folders |
| **Custom** | Any path under the file manager's roots (directory picker) | Owner, group, directory and file modes chosen by the operator | Nothing by default; mount points not crossed without acknowledgement |

- **Root-owned entries count as wrong** inside the config folder of a service that runs as a PUID:PGID or `user:`
  identity, and are re-owned to that identity. Entries owned by another non-root UID are treated as deliberate and
  skipped with a note, unless the operator includes them.
- The check report lists every project and service, what will change and every skipped subtree with the reason.
  The fix offers to stop the affected projects during the change and start them afterwards; files of a running
  database are never re-owned.
- **Prevention.** Before every `up` it runs, HomeControl creates missing bind-mount source directories itself,
  owned by the service's identity, so Docker never creates them as `root:root`. The project view flags existing
  root-owned config folders.
- Named Docker volumes are never touched; only host directories are.
- The check report is also available per project ("Fix permissions" in the project view) and in the install wizard
  when a mount's owner does not match the app's identity.
- API: `GET /api/v1/tools/permissions/profiles`, `POST /api/v1/tools/permissions/check` (scope `files.read` or
  `docker.read`), then the normal `files.permissions.plan/apply`. The Tools screen is built separately.

### Uniform data layout

The owner asked (2026-12-18): "wherever possible, make the volume assignments uniform ie /data/media across
containers ie *arr apps so that users dont have to do location matching/overides etc." This follows the layout
popularised by the [TRaSH Guides](https://trash-guides.info/) for *arr stacks.

**One mount, same path everywhere.** Every container in the media family gets exactly one data mount:
`<dataRoot>` on the host → `/data` in the container. Because every app sees the same paths, a download client and
Sonarr agree on where a file is (no remote path mappings), and imports can use hardlinks and instant moves
instead of copies, since source and destination are on the same mount.

**Standard tree** (onboarding offers to create it under `dataRoot`):

```
/data
├── torrents/   {movies, tv, music, books}
├── usenet/     {incomplete, complete/{movies, tv, music, books}}
└── media/      {movies, tv, music, books}
```

**Which apps.** A reviewed family table in the catalog marks templates whose media and download paths are
configured inside the app, so remapping them to `/data` is safe:

| Family | Examples | In-app paths to use |
|---|---|---|
| *arr managers | Sonarr, Radarr, Lidarr, Readarr, Whisparr, Bazarr | Root folders `/data/media/<type>` |
| Download clients | qBittorrent, Transmission, Deluge, SABnzbd, NZBGet | Save paths `/data/torrents/<type>`, `/data/usenet/...` |
| Media servers | Jellyfin, Plex, Emby | Libraries `/data/media/<type>` |
| Request and helper apps | Overseerr/Jellyseerr, Tdarr, Unpackerr | Same `/data` paths |

For these apps the translator drops the template's separate media and download mounts and adds the single `/data`
mount. Container paths are only rewritten for families in this table, and each family is covered by a VM test
that installs it and imports a file by hardlink. Every other app keeps its template's container paths, mapped to
`dataRoot` subfolders or extra roots by the matcher.

**In-app settings.** Docker cannot set an app's internal root folder or save path. The install result lists the
exact paths to enter (for example Sonarr root folder `/data/media/tv`, qBittorrent save path
`/data/torrents/tv`). Setting them through each app's own API is a later, separately reviewed step.

**Checks.**
- Onboarding checks that `torrents`, `usenet` and `media` are on one filesystem (same device). If they are not,
  hardlinks cannot work and it says so.
- On mergerfs, hardlinks work only within one branch; with the M8 mergerfs module present, onboarding shows the pool's
  create policy and warns when it can split a download and its media folder across branches.
- The identity preset owns the tree, so all media apps share one UID/GID and UMASK (for example `002`), which avoids
  permission mismatches between apps.

### Directory picker (API)

The owner asked (2026-12-18) for the wizard to "provide a file browser type dropdown for selecting the local
directory". Every path field in onboarding and the install wizard (`stacksRoot`, `appdataRoot`, `dataRoot`, extra
roots, per-app overrides) is chosen with a directory picker instead of typed. The screen is the HCIS
[`PathPicker`](../ui/hcis/components/PathPicker.md) design, built separately; M12 provides its API:

- `GET /api/v1/docker/paths/roots` and `GET /api/v1/docker/paths/entries?root=&path=` list **directories only**
  under the file manager's configured roots, using the same confined `os.Root` listing as `/files/entries`
  (ADR 0012): no symlink escape, bounded results, metadata only. Scope `docker.configure`, so the wizard works for
  operators who do not hold `files.read`.
- Each entry returns its name, `uid:gid` and mode, whether it is empty, free space, and a filesystem identity
  (device) so the picker can show the one-filesystem check for the uniform data layout as the operator browses.
- Selections are `{root, relativePath}`. The plan resolves them to host paths, re-checks them at apply time, and
  shows the host path in the review step; the browser never sends a host path.
- **New folder** in the picker does not create anything: it adds the folder to the draft, and the folder is created
  by the confirmed apply step like any other planned directory.
- Paths inside another manager's project directory, or inside `stacksRoot` of another project, are listed but
  marked and not selectable for a new app.

### Presets and variable matching

The owner asked (2026-12-18) that the wizard "look at the variables in container templates or compose that can be
matched against presets that can be reused like PUID/PGID, Timezone, config locations etc." A **preset** is a
host-wide value the operator sets once, in Docker onboarding, and every install reuses.

**Preset set (v1).**

| Preset | Default source | Used for |
|---|---|---|
| `identity` | A `containeridentity` profile (`media-application`, `shared-storage`, …): UID, GID, UMASK, supplemental groups | PUID/PGID/UMASK env, `user:`, `group_add` |
| `timezone` | The host timezone from the host settings module (`timedatectl`) | `TZ` and equivalents |
| `stacksRoot` | Chosen in onboarding (no assumed path) | Where each project's `compose.yaml`, `.env` and `homecontrol.json` live |
| `appdataRoot` | Chosen in onboarding (no assumed path) | Per-app config directory `<appdataRoot>/<project>/<service>` |
| `dataRoot` | Chosen in onboarding; one host directory with the standard tree below | Every media, download and *arr container, always mounted at `/data` |
| `extraRoots` | Optional named roots: `backups`, `documents`, `photos`, … | Apps outside the media layout |
| `network` | `default` or the shared `proxy` network | `networks:` |
| `proxy` | Base domain, entrypoint and certificate resolver from M10 | Exposed web UIs |
| `restart` | `unless-stopped` | `restart:` |

Secrets (passwords, API keys) are never presets: each app gets its own generated or entered value.

**Matching.** The CI translators do the matching for imported entries and record it in the normalized template
(`preset` fields), so the wizard only resolves them. The same matcher runs on the host for user sources and for
existing projects being adopted, using these rules in order:

1. **Platform variables** with known meanings: Unraid defaults (`PUID=99`, `PGID=100`, `/mnt/user/appdata/<app>`),
   CasaOS (`$PUID`, `$PGID`, `$TZ`, `/DATA/AppData/$AppID`), Runtipi and Umbrel (`${APP_DATA_DIR}`,
   `${TZ}`), Coolify (`SERVICE_FQDN_*`), CapRover (`$$cap_appname`, `$$cap_root_domain`), Dokploy (`${domain}`).
2. **Variable names**, case-insensitive: `PUID`/`USER_ID`/`UID` → identity UID; `PGID`/`GROUP_ID`/`GID` →
   identity GID; `UMASK`/`UMASK_SET` → identity UMASK; `TZ`/`TIMEZONE` → timezone.
3. **Container paths**: `/config` and `/app/config` → `appdataRoot`. Media and download paths (`/media`, `/movies`,
   `/tv`, `/music`, `/books`, `/downloads`, `/incomplete`, `/data`) are replaced by the single uniform `/data` mount
   for apps in the uniform layout (below); for other apps they map to the matching `dataRoot` subfolder.
   `/backups` → `extraRoots.backups`. Template descriptions (Unraid `Display`, LinuxServer.io `desc`) can raise or
   lower confidence but never invent a mapping.
4. **Image conventions** declared by the source: LinuxServer.io images always take PUID/PGID/TZ/UMASK even when a
   template omits them; HomeControl adds them for `lscr.io/linuxserver/*`.

Each match carries a **confidence** (`exact` for rules 1, 2 and 4; `likely` for rule 3). Exact matches are filled
in; likely matches are suggested and need the operator's confirmation. Anything unmatched is asked as a normal
wizard field. The review step shows, for every value, whether it came from a preset, the template default or the
operator, and the operator can override any preset value for one app without changing the preset.

**Storage and permissions.** Presets are stored in HomeControl's state database. Reading them needs `docker.read`;
changing them needs `docker.configure` and is audited. Changing a preset does not rewrite installed projects: the
project view lists which projects used the old value, and updating each one is a normal edit plan.

### Lint (index build and install)

| Finding | Index | Wizard |
|---|---|---|
| `privileged: true`, `pid: host`, Docker socket mount, `/` or `/etc` bind mount, `SYS_ADMIN` / `NET_ADMIN` | Kept, flagged | Blocked until the operator types an acknowledgement naming the risk |
| `network_mode: host` | Kept, flagged | Warning; port tracker checks every port the app listens on |
| Device passthrough (`/dev/dri`, `/dev/net/tun`, USB) | Kept, flagged | Asks which host device; shows what it grants |
| `:latest` or no tag | Kept, flagged | Resolves to a digest at install and shows it |
| Plaintext default password | Replaced by `generate: password` | Generated, stored in `.env` (0600) |
| `init:` or `entrypoint:` on a LinuxServer.io image | Removed from imported entries | Blocked (LinuxServer.io: known to be broken) |
| Unknown platform-specific variables (`${APP_DATA_DIR}`, `$PUID` from another manager) | Mapped where known, else entry is `linked` only | n/a |

### Install wizard (API flow)

**WebUI is out of scope for M12 backend work (owner, 2026-12-18):** "dont worry about building the webui. I will
let claude design handle that after you are ready". M12 delivers the API, OpenAPI contract and tests; the screens
are designed and built separately against that contract. The steps below are the API's draft → validate → plan →
confirm → execute sequence; each step is a call on a server-side install draft, so a UI can present them in any
layout.

1. **Pick** an app (search, categories, publisher filter: HomeControl, linuxserver.io, binhex, …). The source,
   license and risk flags are always visible.
2. **Endpoint:** rootful (default) or a configured rootless endpoint.
3. **Ports:** suggested host ports checked against the M11 port map; conflicts must be changed.
4. **Storage:** config path from `appdataRoot`; media and downloads as the uniform `/data` mount from `dataRoot`;
   other paths from `extraRoots` (likely matches
   need confirmation), changeable with the existing path picker under configured roots; shows free space from the
   storage modules. Every path is chosen with the [directory picker](#directory-picker-api).
5. **Identity and timezone:** PUID/PGID/UMASK from the `identity` preset via `containeridentity`, `TZ` from the
   `timezone` preset; privileged groups blocked as today.
6. **Secrets:** generated or entered; written only to the project `.env` (0600), never to the UI, URL or logs.
7. **Network and proxy:** default network, or join `proxy` and create an M10 route (hostname, TLS) for the web
   port.
8. **Review:** exact `compose.yaml` and redacted `.env`, image digests, risk acknowledgements, disk and port
   checks → **confirm** (step-up) → `docker compose config --quiet` → pull → `up -d` → health check →
   result with links. Failures stop and keep the project directory for inspection; nothing is deleted
   automatically.

Generated files follow the Compose guidance: `compose.yaml`, pinned images, `restart: unless-stopped`, named
volumes for app data unless the operator chose bind paths, healthchecks where the template has one, secrets
only through `.env`.

## Phases

| Phase | Scope | Gate |
|---|---|---|
| M12-0 | This design, ADR 0017, decision record, `catalog/sources.json` | Owner review |
| M12-1 | Read-only Docker views (projects with owner, containers, images, volumes, networks) on rootful and rootless endpoints; onboarding detect step. **Implemented, awaiting acceptance:** [notes](M12-1-READ-ONLY-DOCKER.md), [UI handoff](UI-HANDOFF.md) | Debian 13, Ubuntu 26.04 and 26.10 VM runs, distribution Docker and Docker CE |
| M12-2a | Install Docker from Docker's apt repository (fallback: distribution packages), including switching from `docker.io`. **Implemented, awaiting acceptance:** [evidence](../evidence/m12/M12-2a-DOCKER-INSTALL.md), [UI handoff](UI-HANDOFF.md#screen-install-docker-dockerinstall) | ADR 0014/0015 review; VM runs on clean Debian 13 and Ubuntu 26.04, on hosts with `docker.io`, and on a release without a Docker suite (fallback) |
| M12-7 | GPU detect, driver and container-runtime install plans, GPU preset, wizard GPU step and template GPU matching | VM runs (no GPU passthrough: detection and plans with fixtures, toolkit install and `daemon.json` merge on real guests); live check on a GPU host only with owner approval |
| M12-2 | Docker onboarding apply (presets, directories, proxy network); ownership and permission fixes, Tools → Fix permissions; Compose lifecycle for HomeControl-owned and adopted projects; YAML/ENV editor | ADR 0011 review; VM runs incl. `down -v` refusal paths |
| M12-3 | Networks manager | ADR 0011 review; VM runs |
| M12-4 | Catalog schema, curated templates, CI sync job, signed index, host fetch timer | Index signature and schema tests; license review per imported source |
| M12-5 | Install wizard API (draft, validate, plan, confirm, execute) | VM runs installing curated and imported apps, port conflicts, risk blocks |
| UI | Screens for M12 views, catalog and wizard | Built separately (Claude Design) against the M12 OpenAPI contract |
| M12-6 | Rootless guided setup | VM runs on Debian and Ubuntu |
| M10 writes | Proxy routes for HomeControl-owned projects | Uses M12-2/M12-3 |

## Source list

Researched 2026-12-18 from each repository and its GitHub license field; the machine-readable list, with entry
URLs, is [`catalog/sources.json`](../../catalog/sources.json). Every source starts **disabled**; a source is
enabled for import in the pull request that adds its translator, after its license is re-checked.

**License rule.** HomeControl is GPL-3.0-or-later. Entries from CC0, MIT, Apache-2.0 and GPL-3.0 sources can be
imported with their license, copyright notice and upstream link kept per entry. The published index is a
separate data artifact whose NOTICE lists every source. AGPL-3.0 and LGPL-3.0 sources stay `link` until reviewed.
Sources with no license, a noncommercial license, or CC BY-SA 3.0 (not GPL-compatible) are `link` only; an
operator may still add them as a **user** source on their own host. An aggregator's license (for example
Lissy93's MIT) does not cover the feeds it merges.

**linuxserver.io and binhex.** Both publish GPL-3.0 Unraid XML templates (`linuxserver/templates`,
`binhex/templates`; the older `binhex/docker-templates` was archived 2026-03). The LinuxServer.io API has the
richest structured data (ports, volumes, env, devices, capabilities, sysctls, optional flags) and is the preferred
LinuxServer.io input. The owner reviewed LinuxServer.io's policy on 2026-12-18: it does not restrict using the API
or templates. Its rules that affect HomeControl:

- **Known to be broken** (support policy): a custom `init` and an overridden entrypoint. The wizard never sets
  `init:` or `entrypoint:` on a LinuxServer.io image, and the editor warns if an operator does.
- **Unsupported:** containers created or updated by third-party management tools (Portainer is the example) and
  automated updaters (Watchtower). HomeControl is such a tool, so the wizard and project view say that
  LinuxServer.io does not support these containers and point to HomeControl's issue tracker. HomeControl never
  updates images automatically.
- **Branding** applies only to forked or rebuilt images. HomeControl uses the published `lscr.io` images unchanged.
  If it ever builds a derived image, it adds the `branding` file and `LSIO_FIRST_PARTY=false` as that page requires. The Unraid Community Applications feed (5,464 entries, no
license) is used only to discover more publisher repositories, honouring its blacklist and deprecated flags.

**Per-source translators** in the CI build tool map each platform's variables to HomeControl wizard fields:
Unraid (`PUID=99`, `/mnt/user/appdata`, `ExtraParams`), CasaOS (`x-casaos`, `/DATA/AppData/$AppID`), Runtipi
(`form_fields`, `${APP_DATA_DIR}`), Coolify (`SERVICE_PASSWORD_*`, `SERVICE_FQDN_*`), Dokploy (`template.toml`
helpers), CapRover (`$$cap_*`) and Portainer v2/v3 (`env`, `volumes`, `ports`). An entry the translator cannot map
completely is published as `link`, never guessed. Sources that need code execution to render (TrueNAS Jinja and
`ix_lib`, Easypanel TypeScript) are not importable. BigBearCasaOS returned 404 on 2026-12-18 and is not listed.

| Source | Tier | Format | ~Entries | License | Notes |
|---|---|---|---|---|---|
| [Awesome Compose](https://github.com/docker/awesome-compose) | import | `compose-dir` | 39 | CC0-1.0 | Developer sample stacks; imported as category 'Examples', not homelab apps |
| [binhex Unraid templates](https://github.com/binhex/templates/tree/master/unraid/binhex/templates) | import | `unraid-xml` | 68 | GPL-3.0-only | Live; replaces the archived binhex/docker-templates |
| [CapRover one-click apps](https://github.com/caprover/one-click-apps/tree/master/public/v5/apps) | import | `caprover-v5` | 370 | Apache-2.0 | captainVersion 5 YAML; $$cap_* variables become wizard fields; image version is a user variable (pinned at install) |
| [CasaOS AppStore](https://github.com/IceWhaleTech/CasaOS-AppStore/tree/main/Apps) | import | `compose-x-casaos` | 170 | Apache-2.0 | Compose with x-casaos metadata |
| [Coolify service templates](https://github.com/coollabsio/coolify/tree/main/templates/compose) | import | `coolify-compose` | 375 | Apache-2.0 | Compose is base64 in the index |
| [Dokploy templates](https://github.com/Dokploy/templates/tree/main/blueprints) | import | `dokploy-blueprint` | 701 | MIT | Plain compose plus template.toml helpers (${domain}, ${password:32}, ${uuid}, ${jwt}, ${randomPort}) |
| [hotio Unraid templates](https://github.com/hotio/unraid-templates/tree/master/hotio) | import | `unraid-xml` | 27 | GPL-3.0-only | Images rebuilt daily |
| [LinuxServer.io image API](https://api.linuxserver.io/api/v1/images?include_config=true&include_deprecated=false) | import | `lsio-api-json` | 200 | none found (owner reviewed policy: no restriction) | Best structured data (ports, volumes, env, devices, caps, sysctls, optional flags) |
| [LinuxServer.io Unraid templates](https://github.com/linuxserver/templates/tree/main/unraid) | import | `unraid-xml` | 200 | GPL-3.0-only | Live |
| [Runtipi app store](https://github.com/runtipi/runtipi-appstore/tree/master/apps) | import | `runtipi-dynamic-compose` | 270 | GPL-3.0-only | config.json form_fields map well to wizard steps |
| [SelfhostedPro selfhosted_templates](https://raw.githubusercontent.com/SelfhostedPro/selfhosted_templates/portainer-2.0/Template/template.json) | import | `portainer-v2` | 103 | GPL-3.0-only | Stale since 2023-06: imported entries are marked unmaintained |
| [technorabilia LinuxServer.io Portainer templates](https://raw.githubusercontent.com/technorabilia/portainer-templates/main/lsio/templates/templates.json) | import | `portainer-v3` | ? | GPL-3.0-only | Generated daily from LinuxServer.io repos; overlaps lsio-templates (de-duplicate by image) |
| [Lissy93 portainer-templates (aggregator)](https://github.com/Lissy93/portainer-templates) | discovery | `portainer-v3` | 800 | MIT | MIT covers the aggregator, not the upstream feeds it merges (30 sources in sources.csv) |
| [Unraid Community Applications feed](https://github.com/Squidly271/AppFeed) | discovery | `unraid-ca-json` | 5464 | none found | No license |
| [Awesome Docker](https://github.com/veggiemonk/awesome-docker) | link | `markdown` | 400 | Apache-2.0 | Tools and resources about Docker, not installable apps: a link list in the store's Discover tab |
| [awesome-selfhosted data](https://github.com/awesome-selfhosted/awesome-selfhosted-data/tree/master/software) | link | `awesome-selfhosted-yaml` | 1000 | CC-BY-SA-3.0 | Descriptions, tags, licenses and links; no images or compose |
| [Cosmos servapps](https://github.com/azukaar/cosmos-servapps-official) | link | `cosmos-compose` | 150 | AGPL-3.0-only | Custom template language ({if}, {Context.x}) and :latest with auto-update |
| [Docker Official Images](https://github.com/docker-library/official-images) | link | `docker-hub-api` | 181 | Apache-2.0 | Images, not app templates: searchable as 'Official images' with links; manifests in docker-library/official-images |
| [Easypanel templates](https://github.com/easypanel-io/templates) | link | `easypanel-ts` | 900 | none found | TypeScript generators, not compose, and no license: link only |
| [Haxxnet Compose-Examples](https://github.com/Haxxnet/Compose-Examples) | link | `compose-dir` | ? | none found | Large homelab compose collection, no license: link only |
| [imagegenius Unraid templates](https://github.com/imagegenius/templates) | link | `unraid-xml` | ? | none found | No license file: link only |
| [jlesage Unraid templates](https://github.com/jlesage/docker-templates/tree/master/jlesage) | link | `unraid-xml` | 43 | none found | No license file: link only, or a user source on the operator's own host |
| [pi-hosted Portainer templates](https://raw.githubusercontent.com/pi-hosted/pi-hosted/master/template/portainer-v3-amd64.json) | link | `portainer-v3` | ? | none found | Split by architecture (amd64, arm64) |
| [Portainer official templates (v3)](https://raw.githubusercontent.com/portainer/templates/v3/templates.json) | link | `portainer-v3` | 70 | none found | No license found: link only, or a user source |
| [selfh.st apps directory](https://selfh.st/apps/) | link | `selfhst-json` | 1300 | MIT | Positional arrays without field names and data terms unverified: link only for now |
| [TrueNAS apps catalog](https://github.com/truenas/apps) | link | `truenas-catalog` | 597 | LGPL-3.0-only | Compose is produced by Jinja2 plus the ix_lib Python library, so it cannot be imported as data |
| [Umbrel app store](https://github.com/getumbrel/umbrel-apps) | link | `umbrel-app` | 440 | none found | No repository license; umbrelOS is PolyForm Noncommercial 1.0.0 |
| [selfh.st icons](https://github.com/selfhst/icons) | assets | `icons` | ? | CC-BY-4.0 | App icons for catalog entries, with attribution |
