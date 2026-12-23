# Threat model (M0 baseline)

Scope: `hc-api` + web UI as built in M0. Revisit at every
milestone that adds a write path, the broker, plugins or remote access.

## Current scope defaults

The milestone tables below cover individual changes. Since [ADR 0018](../adr/0018-system-account-login.md)
(2026-12-21) only a system account in the `sudo` group can sign in, and it holds every scope in
[KnownScopes](../../backend/internal/auth/users.go): the same reach as its sudo rights on the host.
There are no reader accounts. Scopes remain the server-side check on every route. Rows below that
say "not in DefaultScopes" describe the earlier per-account grants.

## Assets
Host integrity (root), data on disks, admin credentials and sessions, future secrets (DNS tokens, ACME
and TLS keys), audit trail integrity, availability of remote management (lockout).

## Actors
- Unauthenticated network client on the LAN/tailnet.
- Malicious website visited by a logged-in admin (CSRF, clickjacking, XS-leaks).
- Authenticated user with fewer scopes than admin.
- Malicious or compromised plugin/theme author (M3+).
- Compromised upstream or dependency (supply chain).
- Local unprivileged user on the host.

## Trust boundaries
Browser ↔ hc-api (HTTP/TLS) · hc-api ↔ broker (Unix socket, M1+) · broker ↔ host tools/kernel ·
build/CI ↔ release artifacts.

## Threats and controls (STRIDE)

| Threat | Example | M0 control | Status |
|---|---|---|---|
| Spoofing | Password guessing | PBKDF2 600k, per-user/IP lockout, constant-time compare, timing-equalised unknown users | Implemented, tested |
| Spoofing | Session theft via XSS | HttpOnly cookies, strict CSP without inline script, React escaping, lint ban on `dangerouslySetInnerHTML`/`innerHTML` | Implemented, tested |
| Spoofing | Session fixation | New ID on every login, old one destroyed | Implemented, tested |
| Tampering | CSRF on state-changing routes | Exact Origin match + per-session token + SameSite=Strict + JSON-only bodies | Implemented, tested |
| Tampering | Clickjacking | `frame-ancestors 'none'`, `X-Frame-Options: DENY` | Implemented, tested |
| Tampering | Log forging via username | Control characters stripped, JSON encoding | Implemented, tested |
| Repudiation | Admin denies action | Audit log of auth/authz events (0600); write actions audited from M2 | Implemented for the M2-2 service operations (API audit plus the broker's hash-chained operation journal; see the M2-2 section); E2 was waived as a deployment gate by the owner on 2026-11-21. Later write operations have separate reviews |
| Information disclosure | Unauthenticated host data | Every route except `/health` requires a session; `/health` returns no host data | Implemented, tested |
| Information disclosure | Secrets in logs | No secrets reach the audit writer; test asserts password/CSRF/cookie absent | Implemented, tested |
| Information disclosure | Users file readable | Server refuses group/other-readable or symlinked users file | Implemented, tested |
| Denial of service | Hash-flooding login | 4 concurrent verifications, lockouts, 64 KiB body limit, header/read timeouts | Implemented |
| Denial of service | Hung NFS statfs | Network filesystems are listed but not probed | Implemented, tested |
| Elevation of privilege | Web tier → root | hc-api unprivileged, no process execution (guard test), refuses root, hardened unit | Implemented, tested (unit file reviewed, not run under systemd here) |
| Elevation of privilege | Generic RPC/bridge | No generic endpoint; Webmin RPC never used (ADR 0003); unknown `/api` routes 404 | Implemented, tested |
| Elevation of privilege | Theme/plugin code execution | Themes declarative (M3); plugins UI-only by default | Design only |
| Supply chain | Malicious dependency/build | stdlib-only Go, `npm ci --ignore-scripts`, lockfile, reproducible builds, pinned upstream tree | Implemented; signing pending |
| Wrong-target ops | `/dev/sdX` renaming | Overview labels kernel names as volatile; no disk operations exist | Design (M5) |
| Lockout | Network change cuts access | No network writes in M0; timed rollback required later | Design (M11) |

## Residual risks (M0)
1. (Withdrawn 2026-11-25, ADR 0016: Homelab Control no longer detects or links to Webmin.)
2. Sessions are in memory; a restart logs everyone out (availability, not security).
3. No TLS certificate management yet; operators must supply certs or a reverse proxy.
4. `govulncheck`/`shellcheck` could not run in the build environment (network policy); they run in CI.
5. The systemd hardening profile has not been exercised on a real systemd host yet.

## M1 additions: privileged broker (ADR 0008)

New trust boundary: `hc-api` (uid homelab-control) ↔ `hc-broker` (root) over
`/run/homelab-control/broker.sock` (0660 root:homelab-control, systemd socket activation).

| Threat | Example | M1 control | Status |
|---|---|---|---|
| Elevation of privilege | Web-tier compromise asks broker to run a command or read `/etc/shadow` | Closed op registry (4 ops), no args accepted, no generic exec/file/RPC op; registry test fails if ops are added without review | Implemented, tested |
| Elevation of privilege | Command injection via helper arguments | `runner` is the only `os/exec` user (guard test); allow-listed absolute binaries, root-owned, not group/world-writable; fixed argv; argument charset check; replaced env; no shell | Implemented, tested (incl. injection strings) |
| Elevation of privilege | Helper process runs as root | Children run as `homelab-control` via `SysProcAttr.Credential`; observed live under systemd 249/255 | Implemented, verified |
| Spoofing | Another local user talks to the broker | Socket mode 0660 + `SO_PEERCRED` uid allow-list (homelab-control, root); rejections audited | Implemented, verified (`nobody` refused) |
| Tampering | Symlink planted at a root-read path | `O_NOFOLLOW` + regular-file check + size caps to /var or /run | Implemented, tested |
| Denial of service | Slow/oversized/concurrent requests, hung `systemctl` | 5 s read deadline, 16 KiB request cap, 4 MiB response cap; eight nonblocking global slots partitioned as control-plan (1), control-apply (2), services-read (2), system-read (1), packages (1), and storage probe (1); separate one-slot `broker.info` limit; full limits return `busy` without queueing; per-op timeouts killing the process group, output caps, panic containment | Implemented, tested |
| Repudiation | Broker use not attributable | Broker audit log (root 0600): peer uid/pid, actor, op, outcome, duration | Implemented, verified |

**Explicit assumption:** a compromised `hc-api` can invoke any registered op with any claimed scope
(the broker cannot verify end-user sessions). M1 keeps that safe because every op is read-only,
argument-free and returns bounded, non-secret data. Write ops (M2+) need broker-side confirmation and
locking before they may exist. (M2-2 added them for service start/stop/restart: see the M2-2 section below.)

**Sensitive data newly exposed to authorised users:** SMBIOS serials/UUID (scope `hardware.read`),
the full systemd unit list (scope
`services.read`). These are read-only but identifying; grant scopes accordingly.

## M2 PR-1b additions: service logs and hash-chained audit

| Threat | Example | Control | Status |
|---|---|---|---|
| Elevation of privilege | Option or argument injection through a unit name (`--output=…`, `$(id)`, `../`) | Grammar validated in `hc-api` and in the broker; the unit must be listed by systemd; values only inside `--unit=`/`--lines=`; strict argument decoding; fuzzed (`FuzzLogsArgs`) | Implemented, tested |
| Elevation of privilege | journal reader runs with more privilege than needed | `journalctl` as `homelab-control` plus `systemd-journal` only; gid 0 refused; binary allow-listed | Implemented, tested (unit); verified under real systemd in CI |
| Information disclosure | Journal entries contain secrets printed by services | Separate `services.logs` scope, granted by default to new accounts only; capped output; the content is never written to audit logs | Implemented, tested |
| Information disclosure / XSS | Log messages containing HTML or terminal escapes | Control characters stripped server-side; rendered as React text, never as markup (Vitest asserts no element is created) | Implemented, tested |
| Denial of service | Huge or numerous log requests | ≤500 lines, 4 KiB per message, 1 MiB total, 15 s op timeout, broker concurrency limit | Implemented, tested |
| Repudiation / tampering | Audit records edited, reordered, deleted or truncated | SHA-256 hash chain with sequence numbers; checkpoints in journald; `hlctl audit verify`; fail-closed audit for broker results and log reads | Implemented, tested. **Tamper-evident only**: see the limits in `docs/security/AUDIT-LOG.md` (root can rewrite both the file and the journal) |

## M2 PR-1a additions: state database, persistent sessions, audit trail

| Threat | Example | Control | Status |
|---|---|---|---|
| Information disclosure / spoofing | State database copied or read: stolen sessions | Only SHA-256(session ID) is stored; the raw cookie never reaches disk (test checks the DB and WAL bytes); file 0600, directory 0700 `homelab-control`; CSRF tokens stored are useless without the cookie | Implemented, tested (unit + real systemd) |
| Tampering | Symlink or loose permissions planted at the database path, its directory or `-wal`/`-shm` | Refused at start (owner, mode, `O_NOFOLLOW`, regular file) | Implemented, tested |
| Tampering / availability | Failed or partial schema migration; downgrade to an older binary | Each migration in one transaction; consistent backup (`VACUUM INTO`, 0600) before migrating an existing database; a newer schema is refused; failure stops `hc-api` instead of running half-migrated | Implemented, tested (injected failure, backup, refusal) |
| Spoofing | Revoking or listing another user's sessions | List and revoke are scoped to the caller's username; unknown and foreign ids are both 404; revoke needs Origin + CSRF | Implemented, tested |
| Repudiation | API audit edited, reordered or deleted in the database | Same hash chain as the files, journald checkpoints, `hlctl audit verify --db`; a tampered last row starts a new segment instead of being extended | Implemented, tested. Tamper-evident only (`docs/security/AUDIT-LOG.md`) |
| Elevation of privilege | Vulnerability in the large SQLite dependency reaching root | Only `hc-api` (unprivileged) and `hlctl` link it; `hc-broker` is enforced standard-library only (`scripts/check-go-deps.py`); module versions and hashes pinned and reviewed (ADR 0006 amendment 1); govulncheck in CI | Implemented, enforced in CI |
| Information disclosure | Audit trail reveals who signed in, from where, and which logs were read | Separate `audit.read` scope, never granted by default or on upgrade (D-7) | Implemented, tested (upgrade test) |

Not changed: login throttling stays in memory (a restart clears it); admin-side management of other
users' sessions is not implemented (out of PR-1 scope).

## M2-2 additions: service start/stop/restart (ADR 0011, ADR 0008 Amendment 2)

New capability: the first privileged writes. New root child processes (`systemctl` start/stop/restart
only). New assets: the plan-token key (broker memory), the operation journal
(`/var/log/homelab-control-broker/operations.jsonl`, root 0600), step-up state (hc-api memory).

| Threat | Example | Control | Status |
|---|---|---|---|
| Elevation of privilege | Web-tier compromise runs an arbitrary command as root | No generic exec op; three fixed root argv templates in the runner; template ID + validated `.service` target after `--` are the only inputs; root handle reaches `services.unit.apply` only; guard test confines it to reviewed files | Implemented, tested (unit, guard, real systemd) |
| Elevation of privilege | Option or argument injection through the unit or action (`-x`, `--now`, `;`, `$()`, newline, NUL, templates, escapes) | Grammar in hc-api, broker and runner (three independent checks); action enum; strict JSON decode; fuzz test of the write-argument decoder | Implemented, tested |
| Spoofing / replay | A confirmed operation replayed, or a token reused for another unit, action, user or session | Broker-minted HMAC-SHA256 tokens (per-boot key in broker memory), 120 s, single use, bound to op, action, canonical target, actor, session, state digest and risk; restart invalidates all | Implemented, tested (unit + real systemd) |
| Tampering (TOCTOU) | Unit replaced, aliased, edited or its dependents changed between review and execution | Revalidation under the target lock: unit digest (identity, aliases, unit file, state, invocation, PID, safety properties, dependencies) and digest of the affected-unit set must match the token, else `conflict` | Implemented, tested (unit + real systemd out-of-band restart) |
| Denial of service / lock-out | Stopping SSH, the network, D-Bus, Homelab Control itself, storage, or rebooting through a dependency | Built-in protected-unit policy in the broker; names, aliases, unit file, template base; transitive dependency walk (≤96 related units) for stop propagation, pulled-in starts, conflicts, `*Action=` and shutdown triggers; RefuseManual*; refused when it cannot be verified | Implemented, tested (unit tables, real systemd incl. alias to the SSH unit and a two-hop chain) |
| Spoofing | Stolen session or unattended browser stops services | Step-up: password re-entry, 5 min, per session and user, throttled with logins, cleared on logout/revocation/disable; confirmation dialog never replaces it | Implemented, tested |
| Tampering (policy inputs) | A compromised hc-api signals, or reads/writes the output pipe of, an unprivileged `systemctl show` child (same uid) to hide a protected dependent | Apply revalidates and verifies the outcome with the read-only **root** `systemctl.show` template; plan-time reads may be tampered with but are re-checked at apply; repeated properties refused | Implemented, tested (path selection, template snapshot); found in the M2-2 security review |
| Repudiation | Who did what, and did it happen | API audit before execution (fail closed) and after; broker journal intent (fsync) before execution and observed outcome after; interrupted operations recorded at restart with the observed state; hash chains verified by `hlctl audit verify` | Implemented, tested (incl. broker killed mid-operation under real systemd) |
| Information disclosure | Tokens or passwords in logs | Passwords never leave hc-api; journal stores the token ID only; real-systemd test greps journal and broker audit for `hcp1.` and the password | Implemented, tested |
| Tampering (integrity of results) | UI reports success that did not happen | The broker reads the state back and classifies the **observed** result (`succeeded`/`failed`/`uncertain`); a unit that fails after systemd accepted the job is `failed`; no rollback claims; recovery guidance on failure | Implemented, tested (failing disposable unit) |
| Denial of service | Concurrent or slow operations; hung `systemctl` | One lock per unit (`busy`), `--job-mode=fail`, 30 s child timeout killing the group, bounded settle wait, 55 s op timeout, broker concurrency limit | Implemented, tested |

**Limitation (ADR 0011):** a compromised `hc-api` can still plan and apply anything the broker's policy
allows, for any user name, and can claim a step-up; tokens bind requests but do not authenticate the end
user to the broker. The protected-unit policy and the narrow op set carry that risk.

**Not covered in M2-2 (see ADR 0011, Known limitations):** operating on units outside `.service`;
enable/disable, mask, unit-file changes and daemon-reload (added after M2-2); services that are harmful
to stop but not on the built-in list (the operator decides with `services.operate`, included in new account defaults);
mutual exclusion between operations on *related* units; a protected dependent activated in
the moment between revalidation and execution.

## M2-3 additions: boot-time enable/disable, unit views, module registry (proposed; ADR 0008 Amendment 3, ADR 0011 extension)

New capability: persistent boot-time changes (`systemctl --no-reload enable|disable`, root templates) and
read-only unit detail, unit-file contents, timers and sockets. New asset: the administrator's module
setting (`/etc/homelab-control/modules.json`, root-owned). Design and review: `docs/m2/M2-3-DESIGN-REVIEW.md`.
Status below is "implemented, tested" only where tests exist on this branch; owner acceptance is pending.

| Threat | Example | Control | Status |
|---|---|---|---|
| Elevation of privilege | Enablement used to run a SysV script, `--now`, a reload, `mask`, `link` or another verb as root | Two fixed templates with `--no-reload` and one `.service` target after `--`; template snapshot forbids other verbs and flags; SysV (`SourcePath=`), generated, transient, linked and runtime units refused | Implemented, tested (unit, template snapshot) |
| Elevation of privilege / disclosure | A tampered plan-time `show` points the root `[Install]` reader at `/etc/shadow` or a secret file | Paths must be clean, absolute, below the unit directories, end in `.service`/`.conf`, no symlinked component (except merged-usr `/lib`), regular file ≤ 64 KiB; only `[Install]` unit names are kept; digest covers names and paths, not content; apply repeats with the root template | Implemented, tested (path table) |
| Denial of service / lock-out | Disabling SSH, the broker or the API at boot; enabling a unit that conflicts with SSH or pulls in reboot at boot; an alias named like a protected unit | Protected-unit policy on canonical ID, aliases, unit file, `[Install]` aliases and `WantedBy=` targets; boot-time start walk (M2-2 checks) for enable; `Also=`, `RequiredBy=`, `UpheldBy=` refused | Implemented, tested (unit tables) |
| Spoofing / replay | A start token used to enable, or an enablement token reused | Separate token op `services.enablement`; single use; bound as in M2-2; step-up always required (`disruptive`) | Implemented, tested |
| Tampering (TOCTOU) | `[Install]`, drop-ins or enablement changed on the host after review | Digest of unit state, unit-file facts, fresh `is-enabled`, parsed `[Install]`, on-disk files and links, and walk; root revalidation under `service:<id>` + `unit-files` locks | Implemented, tested (unit, container) |
| Tampering (stale view) | A drop-in or `/etc` fragment written without a reload: `systemctl enable` honours it, systemd's loaded view does not list it (probe 7) | The broker resolves the files on disk along systemctl's search path and refuses a mismatch with the loaded view | Implemented, tested (unit, container) |
| Denial of service (unloaded changes) | A drop-in, override or another unit's file written without a reload makes the enabled unit stop SSH at boot (probe 8: three of four measured cases stopped a protected stand-in), or an edit lands between preview and apply | Enable refused while anything in the unit directories changed after systemd's last load (ctime vs. `UnitsLoadTimestamp` / generator-directory time, earliest of realtime and monotonic forms), except own journaled changes; disable checks `Requisite=` on disk | Implemented, tested (unit, container); residual ms race, clock and 249 heuristic limits (design review §3.9) |
| Denial of service (lock-out after reboot) | Disabling a unit that is the only boot-time puller of a remote-access or SSH unit (directly, transitively, via an alias; probe 10) | Boot-pull check from `default.target` without the unit through Requires/Wants/BindsTo/Upholds/Triggers; refusal if a protected unit is reached only through it; fail closed on unknown boot target, uninspectable services, budget; change gate on disable | Implemented, tested (unit, container); D-Bus activation and kernel-command-line boot targets not modelled (design review §3.9) |
| Denial of service (runtime configuration) | A runtime link/drop-in/alias makes a protected unit look started at boot, or a runtime mask hides a unit that conflicts or reboots at boot | Runtime-only relations never anchor; runtime masks, shadowing unit files, aliases and runtime drop-ins hiding a persistent drop-in on reached units refused (enable and disable); safety settings re-derived from persistent files; bounds | Implemented, tested (unit, container incl. netplan, stock runner CI); limits in design review §10, §11 |
| Tampering (search path) | `$SYSTEMD_UNIT_PATH` or a distribution path makes systemd read unit files the review does not, or in another order | Manager `UnitPath` must equal the documented load path, else both actions are refused with the reported path | Implemented, tested (unit; reported paths of five images recorded) |
| Denial of service (lock-out after reboot, current state) | Enabling a unit whose dependency is running now (so not re-checked), whose socket activates a conflicting service, or which conflicts with a unit stopped now but started at boot: the protected unit does not run after the reboot (reproduced on 249/255/259, final review) | Enable boot mode: prune only by the persistent boot graph; follow `Triggers=`; stop-check every conflict that may run at the next boot | Implemented, tested (unit, container with reboot; `f8d3af2e`, `eb2fc2d4`: also hidden persistent relations of unwalked units); udev/D-Bus/kernel-command-line boot starts not modelled (design review §11) |
| Denial of service (affected links) | `disable` removes links `[Install]` does not describe (other targets, `.requires/`, manual aliases, any depth; probe 7) | Bounded scan of `/etc/systemd/system`; any undescribed, runtime or foreign-target link refuses the change; read-back rescans | Implemented, tested (unit, container) |
| Tampering (integrity of results) | UI reports a change that only partly happened | Read-back by root `is-enabled` and the broker's own `lstat` of each expected link; partial = `failed` with the observed links; no rollback claim | Implemented, tested (unit) |
| Information disclosure | Secrets in unit files (`Environment=`, credentials, `--password=` arguments, URLs, continuation lines) | Contents need `services.files` (separate, granted by default to new accounts, implied by no other scope; API and broker check it), are read by `systemctl cat` as `homelab-control` (root-only files never shown), redacted heuristically per logical line, capped, audited fail-closed without content; detail requests no `Environment=`/`Exec*`/credential properties | Implemented, tested (unit); redaction is heuristic and not a secrecy guarantee (positional secrets, quoted headers, query strings are missed); dedicated scope proposed (O-2) |
| Information disclosure | Probing for disabled module routes | Disabled module routes answer exactly like unknown routes, before authentication | Implemented, tested |
| Tampering (configuration) | A compromised hc-api enables a disabled module | The setting is a root-owned file read by the broker itself; the broker refuses the module's ops whatever hc-api does; invalid file disables every module | Implemented, tested |

**Limitations:** no manager reload, so the setting can take effect before a reboot (any later reload, or the first
load of a target) and `systemctl status` on the host shows the old enablement until then; boot-time conditions are not simulated; services harmful to disable but not on the list are
the operator's decision (`services.configure`, included in new account defaults); redaction can miss secrets in
unusual syntax; the ADR 0011 limit for a compromised `hc-api` applies unchanged.

## M2-6 additions: hostname and timezone apply (proposed; ADR 0008 Amendment 4, ADR 0011 extension)

New capability: set the static host name, pretty host name (empty = removal) and time zone through closed
`hostnamectl`/`timedatectl` argv templates, plan → confirm → apply. Preview (`host.settings.preview`) stays
non-executing and never authorizes plan or apply. Not registered in `modules.json` (core route, like storage).
Status below is "implemented, tested" only where tests exist on this branch; owner acceptance is pending.

| Threat | Example | Control | Status |
|---|---|---|---|
| Elevation of privilege | `hostnamectl set-chassis`, `timedatectl set-ntp` / `set-time`, caller-supplied argv, a shell | Two binaries on the allow-list; six closed templates; values after `--`; runner validators; snapshot tests forbid other verbs | Implemented, tested (unit, template snapshot) |
| Elevation of privilege | `host.settings.preview` or `system.read` used to plan or apply | Separate scope `host.settings.apply` in `KnownScopes`, not `DefaultScopes`; API `Server.handle` and the broker both check it | Implemented, tested (API 403, broker e2e) |
| Spoofing / replay | A start token used to set the hostname, or an apply token reused | Token op `host.settings`, action `set`, target `host`; 120 s single-use consume; replay is `invalid_token` | Implemented, tested |
| Tampering (TOCTOU) | Hostname or timezone changed on the host after review | Digest of observed statuses/values plus requested fields; lock `host-settings`; mismatch is `conflict` and nothing runs | Implemented, tested |
| Tampering (integrity of results) | UI reports a kernel rename that `ProtectHostname=yes` hid from `hc-api` | Read-back is hostnamectl/timedatectl; notes say the kernel name seen by hc-api may stay at start-time | Implemented, tested |
| Information disclosure | Requested host names, pretty names, time zones or the plan token in the API audit or the operation journal | Audit args are field names only; journal Observed is statuses and field names; tokens never logged | Implemented, tested |
| Denial of service | Two applies at once | Exclusive lock `host-settings`; second caller gets `busy` | Implemented, tested (unit) |
| Denial of service (identity) | Static host name changed without warning about TLS, mDNS or `/etc/hosts` | Plan payload includes that warning when static would change; confirmation required | Implemented, tested |

**Limitations:** packaged `hc-api` cannot observe a kernel UTS rename; Homelab Control does not update
certificates, mDNS or `/etc/hosts`; NTP, network and users/groups are out of scope; the ADR 0011 limit for
a compromised `hc-api` applies unchanged (it can request any host-settings change the broker's templates
allow). Isolated fixtures only; this slice does not run apply against a production or retained host.

## File manager: confined-root listing (proposed; ADR 0012)

New capability: unprivileged metadata listing of directory entries under administrator allow-listed
confined roots. Scope `files.read` (never default, never implied by `services.files`). No content
download, no writes, no filemin, no broker file op (ADR 0008 unchanged). ADR 0012 remains **Proposed**,
not Accepted.

| Threat | Example | Control | Status |
|---|---|---|---|
| Tampering (jail escape) | `..`, extra slashes, last-component symlink to `/`, jail directory replaced with a symlink after load | `RelPath` before open; each `List` opens the jail with `O_RDONLY\|O_NOFOLLOW\|O_DIRECTORY` and walks relative components with `openat`+`O_NOFOLLOW`; a last-component symlink is never a directory | Implemented, tested (unit; isolated temp jails) |
| Tampering (config) | Missing, empty, world-writable or symlinked `files.json`; root `/`, `/etc`, `/root`, `/proc`, `/sys`, `/home` | Same trust class as `modules.json`; fail closed (no browse); `forbiddenPath` is the lead list | Implemented, tested |
| Tampering (CSRF) | Cookie-only GET of `path=` | CSRF token then Origin on identifier-bearing files GETs (`filesProtectedGET`); refusals not audited | Implemented, tested |
| Information disclosure | Host jail path or file bytes in the API or audit | Public roots are id+label; entries are metadata; short paths in a conservative ASCII alphabet appear as `root=<id> path=<rel>`, other/deep paths as `root=<id> path_sha256=<128-bit digest>`; jail-escape refusals are not audited | Implemented, tested |
| Elevation of privilege | Bridging filemin or a path-taking broker file-read | No filemin; no broker file op; hc-api does not spawn | Implemented, tested |

Jail directory mode is not enforced (only `files.json`). Isolated fixtures only; this slice does not
browse a production or OpenBot host.

## Residual risks after M1
1. (Withdrawn 2026-11-25, ADR 0016: the Legacy Webmin page and broker op were removed.)
2. `systemctl` JSON output is not a stable API; parsers are tolerant and tested against systemd 249/255 only.
3. Real systemd validation used disposable containers (systemd PID 1, cgroup v1 host), not a full VM
   with a real kernel boot; CI adds a GitHub runner VM (pending first run).
4. govulncheck has not run in this environment (blocked); it runs in CI.
5. Sessions and throttling remain in memory.
