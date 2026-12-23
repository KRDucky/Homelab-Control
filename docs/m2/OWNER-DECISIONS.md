# M2 owner decision register

**Date:** 2026-10-21. Each entry is a decision **not** already settled by an accepted ADR or recorded
owner decision.

Already settled, and not asked again:
- the broker model (ADR 0001/0008);
- no Webmin bridge or proxy (ADR 0003);
- secrets in root-owned broker files (ADR 0004 secrets section);
- licensing (ADR 0005);
- stdlib-first (ADR 0006);
- release phases (ADR 0009);
- independent modules plus optional coordinated workflows, the technology scope, and the drive layout designer (owner, 2026-10-21).

| ID | Needed before | Status |
|---|---|---|
| D-1 | PR-1 | **Approved 2026-10-21 (option A)** |
| D-6 | PR-1 | **Approved 2026-10-21** |
| D-7 | PR-1 | **Approved 2026-10-21** |
| D-2, D-3, D-4, D-5 | PR M2-2 (first write) | **Approved 2026-10-23 (option A each)** |
| D-8 | Roadmap shape after M2 | **Decided 2026-11-07 (keep `docs/project/04-ROADMAP.md`; Theme/Plugin SDK is M3)** |
| D-9 | Roadmap shape / M2-6 | **Decided 2026-11-18: keep hostname/timezone in M2** |
| D-10 | Module packaging/toggling | **Approved 2026-11-18: P-1, built-in modules with root-owned `/etc/homelab-control/modules.json`** |
| D-11 | Before package-manager read adapters (M4-1b) | **Decided 2026-11-07 for package-manager CLIs only; Docker/libvirt/ZFS/storcli remain Recommended (not decided)** |
| D-12 | PR M2-5 (drive locator) | **Source supplied and reviewed 2026-11-18; concept reuse recorded. No upstream code copied.** |

---

## D-1 Persistence engine for non-secret state
**Decision:** how to provide the SQLite state store that ADR 0004 assigns to M2, given ADR 0006 (stdlib only).

| Option | Pros | Cons / risks |
|---|---|---|
| A. `modernc.org/sqlite` (pure Go) | `CGO_ENABLED=0` and reproducible builds unchanged; real SQL, WAL, migrations; BSD-3 | Large transitive module set (modernc libc translation); larger binary; dependency review and govulncheck coverage needed |
| B. `mattn/go-sqlite3` (cgo) | Most used; uses real SQLite C | Requires cgo and a C toolchain per distro; breaks the static, `CGO_ENABLED=0` reproducible build verified in Phase 1 |
| C. No SQL: stdlib append-only journals (JSONL + fsync) and JSON snapshot files | No dependency | Queries (audit search, jobs, layouts, resource history) re-implemented by hand; this would likely be replaced later, so the work is done twice |

**Owner decision 2026-10-21: option A approved.** CGO-disabled reproducible builds preserved; ADR 0006 amended for the reviewed exception; dependency and transitive modules pinned and audited; licensing, SBOM and scanning requirements kept; secure state storage, transactional migrations and migration backups.

**Recommended: A.**
- Amend ADR 0006 with a recorded review: licence check, pinned version, `go.sum`, govulncheck, and inclusion in the SBOM and notices generators.
- The DB is owned by `hc-api` at `/var/lib/homelab-control/state.db`, mode 0600.
- The broker's authoritative audit and operation journal stay stdlib files owned by root (see D-2), so a compromised API cannot rewrite history.

**Roadmap impact:**
- A: PR-1 as proposed.
- C: PR-1 shrinks, but every later persistence feature (layouts, jobs, audit search) costs more.
- B: reopens the reproducibility work.

## D-2 Write-operation authorization model (proposed ADR 0011)
**Decision:** how a privileged write is requested, confirmed and executed.

**Proposed model (plan → confirm → execute):**
1. The UI asks the API for a plan.
2. The API calls `<op>.plan` on the broker. The broker:
   - validates arguments;
   - resolves the target (for example, the unit's canonical ID and current state);
   - applies the policy (protected units);
   - returns a preview, the risk class (reversible / disruptive / destructive) and a **plan token**.
3. The plan token is minted by the broker: an HMAC with a per-boot random key, never leaving root memory. It is bound to actor, op, canonical target, an observed-state digest and an expiry (120 s). It is single-use.
4. The user confirms. For disruptive ops the API also requires step-up (D-3).
5. The API calls `<op>.apply` with the token.
6. The broker then:
   - verifies the token and consumes it;
   - takes the target lock;
   - **revalidates** the target and state;
   - writes an intent journal record (fsync);
   - executes;
   - records the outcome (fsync);
   - returns.

| Option | Pros | Cons |
|---|---|---|
| A. Broker-minted plan tokens + revalidation + locks + journal (above) | Replay-proof; TOCTOU bounded; audit outside API control | More moving parts; honest limit: a compromised API can still plan and apply allowed ops, so policy and narrow ops carry the real safety |
| B. API-only confirmation (token in API session) | Simpler | Broker trusts API completely; no replay or TOCTOU guarantees at the root boundary |
| C. polkit interactive authorization | OS-native | Not headless-friendly; distro-divergent; no web UX |

**Recommended: A**, recorded as ADR 0011 before PR M2-2.

**Owner decision 2026-10-23: option A approved.** Tokens minted and verified inside the broker,
120 s, single use, bound to operation, canonical target, actor, session and observed state; target
lock, revalidation, durable intent before execution, outcome after. The threat-model limitation (a
compromised API can still request operations the broker's policy allows) is documented in ADR 0011.

**Roadmap impact:** PR M2-2 implements the generic plan/apply framework once; later write ops reuse it.

## D-3 Step-up authentication for disruptive operations
| Option | Pros | Cons |
|---|---|---|
| A. Password re-entry, valid 5 minutes per session, required for disruptive and destructive classes | No new dependency; uses existing PBKDF2 path and throttling | Protects against session theft or an unattended browser, not against an API compromise |
| B. TOTP (stdlib HMAC-SHA1, RFC 6238) enrollment via `hlctl` | Real second factor | Enrollment UX and recovery codes; more scope for M2 |
| C. None (confirmation dialog only) | Simplest | B3 stays open |

**Recommended:** A in PR M2-2. B as a follow-up PR, in M2 if wanted.

**Owner decision 2026-10-23: option A approved.** Password re-entry, 5 minutes, bound to the session
and actor, existing throttling preserved, never sent to the broker or logged, cleared on revocation
or expiry. Required for stop and restart, and for start when dependencies make it disruptive.

## D-4 How the broker runs root-level service commands
| Option | Pros | Cons |
|---|---|---|
| A. New runner class `root-exec`: allow-listed binary, argv template fixed in code (e.g. `systemctl [start\|stop\|restart] -- <validated unit>`), child runs as root, same timeout, output caps and scrubbed env | Small change, auditable, no dependency | First root child processes; argv templates must stay fixed |
| B. systemd D-Bus API (`org.freedesktop.systemd1`) | Typed API, no parsing | Needs a D-Bus client: a third-party module, or a hand-written protocol implementation |
| C. polkit rule letting `homelab-control` manage units | No root child | polkit not always installed; per-distro rules; grants the API's uid the power directly (defeats the broker) |

**Recommended: A.** It amends ADR 0008 (closed registry; argv templates reviewed per op). B can be revisited if parsing `systemctl` becomes a problem.

**Owner decision 2026-10-23: option A approved** (`root-exec`; ADR 0008 Amendment 2). Fixed
`systemctl` argv with the validated unit as a separate argument; no generic root execution API.

## D-5 Protected-unit policy for service operations
| Option | Pros | Cons |
|---|---|---|
| A. Built-in deny-list enforced by the broker, not configurable in M2. Covers: Homelab Control's own units; `ssh`/`sshd`; `dbus*`; `systemd-*`; `getty@`/`serial-getty@`; `user@`; network managers (`NetworkManager`, `systemd-networkd`, `wpa_supplicant`, `networking`); display managers; and any unit with `RefuseManualStop=yes`. Stop is refused for these; restart is refused unless listed as restart-safe (none in M2-2) | Prevents lockout and self-termination | Admins cannot manage these units from the UI in M2 |
| B. Deny-list plus owner-editable allow-overrides in `/etc/homelab-control/policy.json` (root-owned) | Flexible | Policy file becomes another root-trust input |
| C. No policy, confirmation only | Simplest | Lockout risk |

**Recommended:** A now; B later with its own review.

**Owner decision 2026-10-23: option A approved.** Built-in, broker-enforced, no user-editable
overrides in M2-2; aliases, templates, alternate names and dependencies must not bypass it.

## D-6 Persistent sessions
ADR 0002 schedules "persisted sessions and per-session revocation UI" for M2, but the move from memory to disk changes behaviour.
- **Owner decision 2026-10-21: approved.** Hashes only; existing idle, absolute and count limits; view and revoke own sessions; fixation protections and per-request checks kept.
- **Recommended: yes.** Store only SHA-256(session ID) in `state.db`, keeping the existing timeouts; add a session list and revoke-other-sessions in the UI. Throttle state is persisted too.
- **Alternative:** keep in-memory sessions; restarts log everyone out (availability only).
- **Impact:** part of PR-1.

## D-7 Scope catalogue v1
**Owner decision 2026-10-21: approved**, compatible with existing scopes; logs and audit access are **not** granted automatically to existing accounts.

**Recommended convention** `<module>.<level>`. Levels:
- `read`: inventory and status.
- `logs`: may include sensitive content.
- `operate`: reversible or disruptive runtime actions, e.g. start, stop, restart.
- `configure`: persistent configuration, e.g. enable or disable, edit.
- `destroy`: irreversible data loss, e.g. wipe, destroy pool.

Examples:
- **M2:** `services.read`, `services.logs`, `services.operate`, `services.configure`, `storage.read`, `layout.manage`, `audit.read`, `sessions.manage`.
- **Later:** `storage.plan`, `storage.execute` and `storage.destroy` per technology, `docker.operate`, `vm.operate`, `shares.configure`.

Existing scope names stay valid. Specs 03/addon-03 names (`storage.plan`, `storage.execute`, `shares.*`) map onto this.
- **Alternative:** one coarse `admin` scope. Rejected: it defeats the least-privilege intent of spec 03.

## D-8 Milestone order after M2
`docs/project/04-ROADMAP.md` orders M3 Theme/Plugin SDK → M4 Software Center → M5 disk inventory and bay map → … → M11 containers/VMs.

**Owner decision 2026-11-07 (ask_ui `m2-close-m3-d8`):** keep `docs/project/04-ROADMAP.md`. M3 is Theme SDK + plugin SDK (install/preview/switch/remove theme; load/unload read-only sample plugin). Do not rewrite 04-ROADMAP to the M2-ROADMAP storage-first sequence.

**Recommended (not taken), to deliver usable modules sooner:**
- (a) M2 as in `M2-ROADMAP.md`. This pulls **drive locator Stage A** and the **read-only storage inventory** forward from M5; both are non-privileged.
- (b) Defer the Theme/Plugin SDK (old M3) until after the first storage and container modules. Modules ship as built-in first-party modules (D-10).
- (c) Defer the ADR 0003 parity harness to the first milestone that replaces a Webmin parser.
- (d) Adopt the module milestone sequence in `M2-ROADMAP.md` §4.

**Alternative (taken 2026-11-07):** keep 04-ROADMAP as written. Theme/plugin work comes before any module; useful functions arrive later.

**Impact:** 04-ROADMAP stays as written. It is unchanged here.

## Product-scope answers (owner, 2026-11-07)

Does **not** reopen D-8. M3 remains Theme SDK + plugin SDK. Product scope, not implementation authorization, not M2 close.

- **Identity split:** display/label = serial then WWN; persist/write-target = strongest tier (`wwn:`, `nvme-uuid:`, `serial:`). `/dev/disk/by-id/` is refused for bay assignment. Destructive ops re-verify identity at execution and type-confirm the **label serial**. M2-5 Stage A stored-key contract unchanged.
- **Networking slot:** later-row insert immediately before the former M11. New **M11** is port-use tracker (read-only first), LACP/bonding detect, firewall WebUI for the **active** backend, installed-tooling gate. Former M11–M13 become M12–M14.
- **Ceph:** after M8, unslotted backlog; no 04-ROADMAP row. Cluster create separately reviewed.
- **Module enable/disable:** root-owned `/etc/homelab-control/modules.json` (O-1), not `state.db`.

## D-9 Host administration in M2
- **Recommended:** hostname and timezone as an **optional** M2 slice (PR M2-6). These are low-risk, through `hostnamectl`/`timedatectl`, and they exercise the write framework on a second module.
- Users and groups move to their own milestone: lockout, sudo and UID/GID ownership risks, and they are tied to identity work (PAM is still deferred).
- **Alternative:** no host administration in M2.

**Owner decision 2026-11-18:** Keep hostname and timezone in M2, following the recommended roadmap
scope. This resolves D-9's scope choice; it does not accept M2-6's implementation or authorize
production apply.

## D-10 Module packaging: built-in modules vs plugins
- **Recommended:** first-party modules are **compiled into** `hc-api`/`hc-broker` as independent packages behind a module registry: capability detection, enable/disable, scopes, routes, broker ops.
- Third-party plugins wait for the Plugin SDK (spec 06). This keeps one reviewed broker binary and avoids runtime code loading, which ADR 0001 forbids for privileged code anyway.
- **Alternative:** design the plugin SDK first, so modules are plugins from day one. This is slower and adds a privileged-plugin review problem before any module exists.

**Owner decision 2026-11-18:** Approve P-1: first-party modules are built in, and enablement is
controlled by root-owned `/etc/homelab-control/modules.json`. This closes D-10's architecture choice;
it does not accept every module implementation.

## D-11 Third-party integration libraries (policy for later milestones)
Not needed for M2; recorded so it is not decided ad hoc.
- **Owner decision 2026-11-07 (`m4-1b-owner-words`):** package-manager CLIs are allowed as closed argv templates with stdlib parsing. Do not use PackageKit, libdnf, libalpm, or Go package-manager libraries. This decision covers package-manager read operations only; it does not authorize package writes or change the existing Docker, libvirt, ZFS, or storcli entries below.
- **Docker:** Engine API over the Unix socket with stdlib `net/http`; no SDK.
- **libvirt:**
  - `virsh` argv templates with XML/`--print-xml` parsing (stdlib), or
  - the pure-Go `digitalocean/go-libvirt` (Apache-2.0; ADR 0006 review).
- **ZFS:** `zpool`/`zfs` JSON (`-j`, OpenZFS ≥ 2.3) or `-Hp` output.
- **Broadcom `storcli`:** proprietary; invoke only if the user installed it, never bundle.

**Recommended:**
- the stdlib approach for Docker;
- `virsh` first for libvirt, re-evaluated at the virtualization milestone;
- `storcli` optional.

## M4-1b owner words (2026-11-07)

**Source:** owner ask_ui `m4-1b-owner-words`.

- The first checkpoint is read-only. Package install, repository, and update writes need separate approval.
- Package-manager CLIs may use closed argv templates with stdlib parsing. Do not use PackageKit, libdnf, libalpm, or Go package-manager libraries.
- Use `packages.read` for the read checkpoint. Leave `packages.manage` unused until the write ADR.
- The Software Center is a `modules.json` module. The owner chose this over the lead's core-route recommendation; do not restore a core route.

## D-12 Source of the "HBA Viewer" concept and reuse terms
**Owner direction (2026-10-21):** reuse the existing HBA Viewer concept inside Homelab Control rather than
building a separate drive-location system.

**Status:** source supplied and reviewed; the HBA Viewer concept is reflected in M2-5 Stage A. No
upstream code was copied because the supplied project is a separate Cockpit/Python application whose
privileged helper, controller discovery, and persistence model do not fit this Go/React slice.
- **Correction:** the owner clarified that the HBA Viewer and the Linux Storage Manager are **distinct projects**. The Storage Manager is not the intended source.
- **Owner decision 2026-11-18:** the owner selected code contributed under GPL-3.0-or-later.
- **Source supplied by owner 2026-11-18:** https://github.com/KRDucky/hbaviewer-cockpit, reviewed at
  `8061595c51cf21990a0ec9d0f33ea5afd514234e`. Its `LICENSE` is MIT and credits Ian (Cockpit port),
  DevlinDelFuego (original Unraid-LSIUtil), and FugginOld (Unraid-HBAviewer fork). Do not describe it
  as GPL or remove those credits. MIT is compatible with this GPL-3.0-or-later project; no source code
  was copied in this slice, so no third-party notice was added.
- **Disposition:** the relevant bay-layout concept is reused: user-defined enclosures and bays,
  stable drive identity rather than `/dev` names, manual assignments, and explicit present/missing/
  mismatch states. M2-5 Stage A implements those boundaries with the project’s existing Go/React and
  state-store architecture. Hardware discovery, controller/LED actions, and the upstream privileged
  Python/Cockpit runtime remain out of scope.
- **Blocks:** none for M2-5 Stage A source identification or concept reconciliation. Any future code
  import requires a file-level provenance/license review and preservation of the MIT notice; any
  relicense of third-party code is not implied.

---

## Post-merge record: M2-2 acceptance item E2 (2026-10-27)
**Source:** the owner's message titled "HomeControl — Documentation Reconciliation Decisions", sent 2026-10-27 at
00:38 America/Chicago (05:38:54 UTC), in Claude Code session https://claude.ai/code/session_01PcnJ5uXahpyCLU3FrjHqki.

**Decision, in the owner's words:** "E2: Deferred, not waived. Workstation-VM browser validation remains an open
acceptance item and is required before enabling `services.operate` in a real deployment. Do not describe E2 as
passed."

**Scope note (not part of the owner's text):** the decision names E2 only. It does not cover E4 or any other acceptance
criterion, and it was given after PR #28 merged (2026-10-26), so it does not retroactively satisfy the merge condition
in `M2-SECURITY-ACCEPTANCE.md`. Current status of the criterion: `M2-2-ACCEPTANCE.md`.

## Post-merge acceptance closure (2026-10-29)

**Source:** the owner's project conversation: “I approve closing E2/E4 and preparing the documentation PR”. E2 and E4 are closed on [final combined-main KVM evidence](../evidence/m2/vm-final-main-d812995e/README.md), source `d812995e`, CI 40666815912: Ubuntu 26.04.1, Fedora 44 and upstream Arch. The earlier October 27 deferred-not-waived quotation remains the decision at that time.

Earlier owner validation instructions explicitly record E2 acceptance and W1 review/sign-off on October 27 based on the owner's Ubuntu run, with non-Debian validation deferred. The owner also explicitly authorized the updated Ubuntu U1 baseline and retest in “Final Ubuntu 26.04.1 Acceptance Rerun (U1)”. These sources are conversation instructions, not inferred GitHub review events.

Closure does not retroactively satisfy PR #28's pre-merge condition, enable production `services.operate`, authorize another privileged operation, or authorize M2-3. The evidence index preserves the Ubuntu phase-gap and reused-install caveats. This approval permits a documentation PR; merge remains an owner action.

## M2-3 development authorization (2026-11-04)

**Source:** the owner's instruction "Implement Homelab Control M2-3: Expanded Service Management", 2026-11-04,
section *Owner authorization*: "M2-2 is complete. I authorize M2-3 development and isolated testing within the
scope below. Production activation and merge remain separate owner decisions." The instruction states that it
supersedes older statements that M2-3 is unauthorized, only for its scope (boot-time enable/disable with a
separate `services.configure` permission, read-only timer and socket views, unit details, a minimal Services
module registry). It excludes mask/unmask, unit editing or creation, a generic daemon-reload, arbitrary commands,
production changes and new dependencies, and M2-4, M2-5, M2-6 and M3 (M2-5 and M2-6 remain mandatory before M3).

**Not decided by it:** acceptance of the M2-3 implementation, merge, production activation of
`services.configure`, and the items below. Implementation and evidence: `M2-3-DESIGN-REVIEW.md`,
`M2-3-ACCEPTANCE.md`.

### Items for the owner's review of M2-3
| ID | Question | Implemented proposal (pending) |
|---|---|---|
| O-1 (D-10) | How first-party modules are packaged and toggled | Built-in, compiled-in modules behind `internal/modules`; root-owned `/etc/homelab-control/modules.json`; no UI/API to change it; invalid file disables all modules. P-1/D-10 approved 2026-11-18. |
| O-2 | Scope for unit-file contents | (Superseded by P-2: `services.files`, 2026-11-05.) Originally reused `services.logs` (existing non-default scope for sensitive content). Alternative: a dedicated scope, e.g. `services.files` |
| O-3 | Risk class of enable/disable | `disruptive` (step-up always), stricter than the roadmap's "persistent → reversible" |
| O-4 | `--no-reload` | No manager reload (the excluded generic daemon-reload). The setting is written to disk at once and applied at the next boot **or earlier**, at any later daemon-reload or first load of a target (corrected 2026-11-04, probe 7 P19/P20); host `systemctl status` shows the old value until then |
| O-5 | Refused constructs | `Also=`, `RequiredBy=`, `UpheldBy=`, `DefaultInstance=`, template instances, `.socket`/`.timer` enablement, SysV/generated/linked/runtime units are refused, not supported; each could be a later, separately reviewed extension |

### Design proposals for the owner's final approval (P-1…P-9) — PROPOSALS, NOT DECISIONS
Status of each item below is shown individually. The owner asked (2026-11-04) for these to be prepared
for final approval; implementation authorization is not acceptance. P-1/D-10 was approved 2026-11-18;
the other proposals remain open unless their row says otherwise. Each item states what the branch
implements now. Evidence: `M2-3-DESIGN-REVIEW.md` §1, §1.1, §1.2, §7, §8.

| ID | Proposal | Implemented on the branch now | If approved | If rejected |
|---|---|---|---|---|
| P-1 (O-1, D-10) | Root-owned module configuration `/etc/homelab-control/modules.json` | Yes | D-10 can be closed with this mechanism | Choose another source; the broker must still not trust `hc-api` for it |
| P-2 (O-2) | A separate permission for unit-file contents (e.g. `services.files`), never default, **not implied by** `services.logs` | Yes, after the owner's authorization of 2026-11-05 (contents need `services.files`) | Implement as a focused change (scope, broker registry, API route, OpenAPI, UI gating, tests) | Keep `services.logs`; heuristic redaction stays the only extra control |
| P-3 (O-3) | Password confirmation (step-up) for every boot-time change (`disruptive`) | Yes | Keep | Re-class as `reversible`; a stolen session could change boot settings without the password |
| P-4 (O-4) | `--no-reload`, with the measured semantics below | Yes | Keep | Adding a reload is excluded by the M2-3 instruction; it would need its own authorization |
| P-5 (O-5) | Explicit refusal of unsupported constructs | Yes | Keep the list; extensions reviewed separately | Name constructs to support; each needs its own review |
| P-6 (new) | Enable (and, since `ad725d43`, disable) fails closed while unit files changed after systemd's last load (§8). Its former second half — refusal whenever runtime unit configuration exists — was replaced under P-8 in `00fb7f2b` | Yes | Keep | The only safe alternative found is to reload (excluded) or to rebuild the boot graph from disk (not feasible here) |
| P-7 (B-1) | Disable refuses when the affected boot dependency relationships reach a protected unit | Yes, since `ad725d43`/`ae937d8a` (implementation pending owner review) | **Safety objective approved by the owner, 2026-11-05** (below); the implementation is not approved by it | — |
| P-8 (B-2) | How to treat runtime unit configuration in `/run/systemd/system` | Option 3 since `00fb7f2b` (implementation pending owner review) | **Approach (option 3) approved by the owner, 2026-11-05** (below); the implementation is not approved by it | — |
| P-9 (new, final review) | Enable is judged against the **next boot**, not against what is running now (boot mode; `M2-3-DESIGN-REVIEW.md` §11) | Yes, since `f8d3af2e`, completed in `eb2fc2d4` (correction for owner review) | Keep | Revert to the M2-2 start walk: enabling can then break a protected unit at the next boot (reproduced) |

### Final decision record for M2-3 (2026-11-05, candidate for KVM Phase A)
Only what the owner wrote is a decision; everything else is a proposal. An approved **objective** or
**approach**, or an authorization **to implement**, is not acceptance of the implementation. Branch state:
product commit named in `M2-3-ACCEPTANCE.md` ("Revisions").

| ID | Subject | Owner decision so far (verbatim below) | Implementation | Still needed from the owner |
|---|---|---|---|---|
| D-10 | Module packaging and toggling | **Approved 2026-11-18 (P-1)** | Built-in modules + root-owned file | Closed |
| P-1 | Root-owned `/etc/homelab-control/modules.json` | **Approved 2026-11-18** | Implemented | Closed for architecture choice |
| P-2 | Separate `services.files` permission for unit-file contents | **Implementation authorized** 2026-11-05 | Implemented (this round) | Accept the implementation |
| P-3 | Step-up for every boot-time change (`disruptive`) | None (proposal) | Implemented | Approve |
| P-4 | `--no-reload`, effective at the next reload or boot | None (proposal) | Implemented | Approve |
| P-5 | Refusal of unsupported constructs | None (proposal) | Implemented | Approve |
| P-6 | Change gate for unreloaded unit-file changes (both actions) | None (proposal) | Implemented | Approve |
| P-7 | Disable refuses when boot relations reach a protected unit | **Safety objective approved** 2026-11-05 (not an implementation) | Implemented (R15–R18, R21–R23) | Accept the implementation |
| P-8 | Runtime unit configuration: option 3 (narrow, fail-closed checks) | **Approach approved** 2026-11-05 (not the implementation) | Implemented (R19, R21–R25) | Accept the implementation |
| P-9 | Enable judged against the next boot, not the current state | None (proposal; arose from the final review) | Implemented (R20, R23) | Approve and accept |

Recommendations (not decisions): approve P-3…P-6 and P-9; accept P-2, P-7 and P-8 after
reviewing `M2-3-DESIGN-REVIEW.md` §10–§12. Trade-offs: P-1 needs root and a restart to change; P-3 asks for the
password at most every 5 minutes; P-4 can apply before a reboot (any later reload); P-5 leaves static,
template and socket/timer-enabled units unmanaged; P-6 makes both actions wait for a reload or reboot after
any unreloaded change; P-7 over-refuses when the unit is the only persistent puller of a protected unit started
otherwise; P-8/P-9 refuse on hidden or uncertain runtime configuration and do not model udev, D-Bus activation
or the kernel command line; P-9 changed no decision in the enable survey but plans take up to ~1 s; P-2 is one
more permission to grant and must be removed before a downgrade.

Separately authorized steps (not part of this record): KVM Phase A; KVM Phase B (systemctl wrapper,
deliberate broker kill); merge; production activation; DCO.

**P-2 owner authorization (2026-11-05), verbatim:** "I authorize implementing services.files:
- Never granted by default or implied by services.logs, services.read, services.operate or services.configure.
- Required in API and broker for unit-file contents.
- Update capability-aware UI, OpenAPI, scope validation, tests and documentation.
- Preserve audited reads and bounded output.
- Explain that redaction is heuristic and this permission may disclose sensitive configuration.
- Document downgrade compatibility."
Implemented as prepared (scope below; `M2-3-DESIGN-REVIEW.md` §12); acceptance of the implementation remains the owner's.

**P-2 scope (as implemented).** A new permission `services.files` —
"read unit file and drop-in contents" — required instead of `services.logs` by exactly one route and one broker
operation: `GET /api/v1/services/units/{unit}/contents` (`backend/internal/api/server.go`) and
`services.unit.contents` (`backend/internal/broker/ops/ops.go`; the broker checks the scope itself). Never in
`DefaultScopes`, not implied by `services.logs`, `services.read` or any other scope. Changed: `auth.KnownScopes`
and the scope constant; the route and op registry entries; the OpenAPI scope enum and `x-required-scope`; the
Services module's scope list (`internal/modules`); a separate capability `unit_files` and the UI's unit-file gating and
explanation (`App.tsx`, `Services.tsx`, `UnitDetailPanel.tsx`); user guide (with downgrade steps), design review and
threat model; tests (scope never default or implied, capability, guard route/OpenAPI scope consistency, broker
refusal with every other scope, API 403 with every other scope and no broker call, UI, browser B19–B20, scenario). Unchanged: unprivileged `systemctl cat` as the service account, root-only files never shown, heuristic
redaction, limits, audit-before-release. No new privileged operation or template.
*Compatibility:* the contents route exists only on this unmerged branch (not on `main`, not in
`v0.1.0-dev.1`), so no released client or account changes. On a host running the branch, an account with
`services.logs` keeps journal logs but loses unit-file contents until granted `services.files`
(`hlctl user scopes`). A users file containing `services.files` is rejected by builds that do not know it, and
`hc-api` then does not start (`users file: … unknown scope`) — the same already applies to `services.configure`;
remove the scope before a downgrade.

**P-8 owner decision (2026-11-05), verbatim:** "I approve investigating and implementing P-8 option 3: replace the
blanket /run/systemd/system refusal with narrowly scoped, fail-closed checks. This approves the approach, not
acceptance of the implementation. Preserve P-7's protected-access safety objective."
Implemented in `00fb7f2b` (`M2-3-DESIGN-REVIEW.md` §1.4, §3.4, §10, including the review of what the relevance
calculation can miss). Acceptance of the implementation remains the owner's.

**P-8 options as presented before the decision (B-2).** Measured on the GitHub Ubuntu 24.04 runner VM: netplan's
entries in `/run/systemd/system` make every enable and disable refused. Options:
1. *Keep refusing* (current): fail closed; the feature is unusable on netplan-based Ubuntu hosts.
2. *Exclude `/run/systemd/system{,.attached}` like the generator directories*: usable; residual — manual
   runtime configuration (`systemctl --runtime mask|enable`, tools writing there) is loaded now but absent at
   the next boot and is not evaluated (for example a runtime mask hiding a conflicting unit from the review).
3. *Refuse only runtime entries that relate to the review's units* (masks or links naming a unit in the enable
   start walk or in the disable boot-pull sets): usable where netplan's entries concern only network units the
   review does not reach; needs design and real-host measurement; still not a guarantee.
4. *Allow-list known generator-produced runtime entries* (netplan): narrow but distribution-specific and
   fragile.
Recommendation for review: option 3, measured on the KVM guests, with option 1 retained until then. The
choice belongs to the owner.

**P-1 detail.** Validation: strict decoding (`version` 1, known IDs, no unknown fields, size limit); refused if a
symlink (`O_NOFOLLOW`), not a regular file, not root-owned, or group/world-writable; any error disables every
optional module (logged). Enforced independently by the broker (`module_disabled`, before the scope check) and
by `hc-api` (404 identical to unknown routes, before authentication). `/etc/homelab-control` is
`root:homelab-control 0750` in the packages, so `hc-api` cannot delete the file (deleting it re-enables modules).
Trade-offs: root and a restart of both units are needed to change it; a process reads it at start only.

**P-2 detail.** Heuristic redaction is not a secrecy guarantee: known gaps are positional secrets
(`-u user:pass`, `-pSECRET`), quoted header values, URL query strings and secret settings under other names;
a continuation-line gap was found and fixed (R6). Root-only files are never shown; every read is audited.

**P-3 detail.** A boot-time change is persistent, can take effect before a reboot (P-4) and is observed later,
when nobody watches the dialog. Cost: one password entry per 5-minute window.

**P-4 detail (measured on systemd 249, 255 and 259; probe 7 P19/P20, probe 8 P24).**
- *Immediately:* the links are created or removed on disk; `systemctl is-enabled` reports the new state; the
  running manager's dependency graph is unchanged (`multi-user.target` does not `Want=` a newly enabled unit,
  still `Wants=` a disabled one); `show -p UnitFileState` is stale; `NeedDaemonReload` may become `yes`.
- *At a later reload* (by anyone; package installs and updates commonly run one): the manager applies the new
  links; a later start of the target then starts (or no longer starts) the unit. The first load of a target
  that was not loaded yet already reads the new links, without a reload.
- *At reboot:* the new setting is used.
- *Unchanged:* the running state (no `--now`), and other ways a unit starts (`Requires=`/`Wants=` from other
  units, socket/timer/path/D-Bus activation, manual starts).
- Never promised: "takes effect only at the next boot".

**P-5 detail.** Refused, each with a reason in the plan error: `Also=`, `RequiredBy=`, `UpheldBy=`,
`DefaultInstance=`, specifiers, continuations, resets and unknown keys in `[Install]`; templates and instances;
`.socket`/`.timer` enablement; SysV, generated, transient, linked, runtime, masked, static, indirect and alias
states; `Alias=` naming an existing unit; non-symlink files at link paths; unit files on disk that differ from
systemd's loaded view; links to the unit not described by `[Install]`; runtime links; links pointing elsewhere;
shared drop-ins with an `[Install]` section; (enable) any unit-file change systemd has not loaded (P-6);
(disable) `Requisite=` on disk from a protected unit or a shared drop-in.

**P-6 detail.** Measured (probe 8): changes written without a reload — a new shared drop-in, the unit's own
edited fragment, or **another** unit's edited file — are invisible in systemd's loaded graph but used at the
next boot; three of the four isolated cases stopped a stand-in protected service. Behaviour: enable is refused
until the next reload or boot whenever anything in the unit directories changed after the last load, except
Homelab Control's own journaled enablement changes. Trade-offs: after an administrator's unreloaded change, a
package that does not reload, runtime unit configuration, or an interrupted Homelab Control operation, enable is
unavailable until a reload or reboot (disable stays available). Since `ad725d43` the gate applies to **disable as well**
(its boot-pull check uses the loaded graph); own journaled changes stay excused, but after an interrupted
operation or another unreloaded change neither enable nor disable is possible until a reload or reboot.
Measured: a fresh install with the documented first steps is **not** affected (probe 9, all four versions; an earlier rule with a 100 ms margin would have
been, R14). On systemd 249 the last reload time is the generator directory's change time (measured on 249,
255 and 259, but not a documented interface). Not yet measured: cloud-image boots (cloud-init, netplan).

**P-7 owner decision (2026-11-05), verbatim:** "I approve the safety objective behind P-7: disable must refuse
when the affected boot dependency relationships reach a protected unit, including remote-access units. This
does not approve a particular implementation or broader privileged operations."
Implemented in `ad725d43` and corrected in `ae937d8a` (`M2-3-DESIGN-REVIEW.md` §1.3, §3.4, §9): the boot graph from `default.target`
without the unit, through `Requires=`/`Wants=`/`BindsTo=`/`Upholds=`/`Triggers=`; refusal when a unit
reached only through the disabled unit is protected by any name; fail closed on unknown boot target,
uninspectable services and walk budget; disable also requires that nothing changed on disk after the last
load. The implementation, its limits and its over-refusal behaviour remain for the owner's review.

**P-7 background (before the decision).** Measured with a unit test: disabling a unit that `Wants=`/`Requires=`/`BindsTo=`/`Upholds=`
`wg-quick@wg0.service` is accepted today. A remote-access or other protected unit started only through that
unit no longer starts at the next boot. A strict rule (refuse whenever such a dependency is protected) would
also refuse units that merely require an always-started protected unit (for example `dbus.socket`); the
proposal therefore refuses only when the protected dependency is not itself enabled at boot (`is-enabled` other
than `enabled`), and needs the owner's choice.

## Continuation through M2-6 (owner, 2026-11-05)

Owner direct project conversation instructions: “continue through M2-4 and through M2-6” and “work with claude on this”. This authorizes collaborative implementation and isolated tests of M2-4, M2-5 and M2-6, following each prerequisite and security/acceptance gate. M2-5 and M2-6 were already made mandatory, not optional. M2-4 includes LVM2 RAID and SSD-cache discovery and selectable Serial/ID (default) or WWN display with independent corroborated identity. M2-5 is the Stage A drive locator with app-state layouts and explicit manual/unverified provenance. M2-6 is hostname/static+pretty and timezone only, using reviewed ADR 0011 typed plan/confirm/apply operations.

The owner previously authorized pushes/merges once satisfied and explicitly adding their DCO signature for M2-3/M2-4. That signature exception does not automatically extend to M2-5/M2-6. No owner design acceptance, retained-VM mutation/deletion, production settings/permissions or M3 approval is inferred. The O-1 update below separately authorizes disposable validation for the storage probe. D-12's supplied MIT source and concept-reuse disposition are recorded above. New source/helper designs remain review proposals until reviewed; development is not deployment.

## Storage probe O-1 (M2-4; distinct from O-1/D-10 module configuration)

**Owner update, 2026-11-18:** “O-1 decision updates to ALL AHEAD GO.” This authorizes proceeding with the separate native, read-only storage-probe implementation and its isolated validation, including a narrowly designed read-only raw-block-device access policy for enumerated eligible devices. The helper reads native LVM metadata from pinned read-only descriptors and uses fixed `blkid` invocation only; it performs no storage writes, mounts, character-device access, `CAP_SYS_ADMIN`, or live device-mapper status reads (O-2). Device access is constrained by a closed systemd device policy with read-only access to reviewed block-device classes, and the helper reports partial/unavailable results rather than treating denied access as an empty inventory. The API trigger is an explicit CSRF-protected POST under the separate, non-default `storage.probe` scope, with count-only audit and broker-side rate limiting; no polling GET probes disks.

This approval covers implementation and isolated testing only, including disposable validation for this O-1 work. Use disposable test media in disposable VMs/containers; do not probe host or production disks. It does not approve enabling the socket on a host, production activation/deployment, M2 acceptance, or O-2.

## M2 closeout continuation authorization (2026-11-18)

**Owner instruction:** “do what needs to be done to complete M2. Dont ask me what to do. Use your best judgement. Use claude's VMs for testing. Fix the issues that pop up. when it is ready, open a PR for M2.”

**Recorded scope:** continue the already authorized M2-3 through M2-6 and file-manager work, repair issues found by review, run the required checks and isolated VM validation using the Claude VM pool, and open one M2 pull request when the candidate is reviewable. This does not authorize merging the PR, production activation/deployment, or any host/production mutation. It does not waive mandatory tests or security findings. Any M2 design proposal still needs an evidence-based disposition in the PR; this record does not mark a specific proposal accepted before its supporting checks complete.

## KISS and LAN bar (owner, 2026-11-20)

The owner set the administration bar and the way to finish M2:

- This is a LAN web app. A system-account login over HTTPS, as in Cockpit and Webmin, is enough. Do not add security that makes normal administration harder, and do not block M2 closeout on extra gates.
- Do the simple thing. Do not over-engineer.
- M2-6 stays hostname and timezone only, applied with `hostnamectl` and `timedatectl`. No custom stack, NTP, or network settings.
- The last M2 acceptance step is a cleanup of the existing code: clean and efficient. No new features and no new architecture.
- A disposable test VM that ignores ACPI shutdown gets a force power-off and the test continues. Do not undefine it or delete its disk unless the task says to.
- Until M2 is production ready, do not ask the owner questions. Decide and proceed.

## Debian and Ubuntu first (owner, 2026-11-20)

The owner: focus development on Debian and Ubuntu. Those are the primary platform targets. Fedora and Arch stay on the back burner. They are nice to have, and they do not block the release. After a production release for Debian and Ubuntu, return to the Fedora and Arch versions.

Do not start new Fedora or Arch guest work, package work, or acceptance work for the current release. Existing Fedora and Arch evidence stays history. This does not mark M2 accepted or production-active.

Ignore SELinux work for this release. Do not extend `packaging/fedora/selinux/`. The AppArmor profile that this release needs is already in `packaging/debian/apparmor/` (`hc-storage-probe`), exercised in enforce mode on Debian 13. Build another profile only if a Debian or Ubuntu run shows that one is not enough. Ubuntu remains unvalidated for that profile.

## Service management is production (owner, 2026-11-21)

The owner: if it is a function of systemctl or systemd, it is in scope, and M2 management is production.

Recorded here:

- `services.operate` and `services.configure` are production. New `hlctl user add` with no `--scopes` grants them, plus `services.logs`, `services.files` and `services.systemctl`. An existing users file is not rewritten. One scope does not imply another. `audit.read` stays off.
- `services.systemctl` is the closed template set: start/stop/restart/reload of any unit type the query grammar allows, mask, unmask, drop-in edit, daemon-reload, daemon-reexec, host power (poweroff, reboot, halt, suspend, hibernate, hybrid-sleep, kexec, soft-reboot), and the other verbs named in the registry. It is not a shell.
- The older start/stop/enable paths stay `.service`-only. Protected units (SSH, Homelab Control, journald, and the rest of the existing list) are still refused. Activating a power target through a unit verb is still refused. Host power is its own verb.
- `systemctl link`, `set-property`, a chosen kill signal, and `switch-root` are not templates.
- A drop-in write does not reload systemd by itself.
- E2 was not run. It is not a deployment gate.
- Issue #90 and GitHub milestone 3 are closed. That does not accept Proposed ADRs that this note does not name, and it does not start M3 or M4.
- A free-form shell stays out. Packages, storage writes, containers, and user or group management stay out.

## APT settings and mirrors (owner, 2026-11-24)

- The owner asked for APT tunables as checkboxes in the Software Center and a tool that finds the fastest
  mirror and configures it for the repositories.
- Asked whether to stay read-only, the owner chose **"Authorize both writes"**: writing the managed APT
  settings file and changing the archive mirror, under ADR 0011.
- Asked how the vendor source files may change, the owner chose **"Edit URIs in place"**: only the URI of
  official archive entries changes, with a backup and a diff in the plan; keys and `Signed-By` stay.
- This does not authorize package installs, removals, upgrades, metadata refresh, new repositories or keys.
  `apt` (rather than `apt-get`) was considered and kept out: apt(8) directs scripts to `apt-get`.

## Independent project; Webmin removed (owner, 2026-11-25)

- The owner stated: "the webmin/compat is supposed to be removed from the codebase since we are not a fork of
  webmin", and then: "i want to completely remove it from the repo".
- Asked what happens to the Legacy Webmin detection page, the owner chose **"Remove the feature too"**.
- Asked how to handle the fork framing in rules and docs, the owner chose **"Rewrite as independent"**.
- Recorded in ADR 0016, which supersedes ADR 0003 and ADR 0007. The Git history is rewritten so no commit
  contains `compat/`.

## Use the standard storage tools; activate the read-only helper (owner, 2026-11-25)

- The owner directed: "We are not reinventing the wheel, if OSS/FLOSS/FOSS code already exists to do the
  thing, it should use that ... We only want new, custom code where needed." The custom part named is the
  physical disk location (bay) map.
- Asked how the standard tools should reach the disks, the owner chose **"Activate read-only helper"**:
  `hc-storage-probe` is the one place that runs a closed list of read-only tool commands, with read-only
  block-device access and `CAP_SYS_RAWIO` for smartctl. The main broker stays sandboxed.
- Asked how to deliver, the owner chose **"One PR per module"** across M5–M9.
- First PR (M5): lsblk, smartctl and pvs/lvs replace the native LVM reader (`lvmmeta`) and blkid.

## NVMe SMART: grant CAP_SYS_ADMIN to the storage helper (owner, 2026-11-25)

- After the M5 VM runs showed the kernel refuses the NVMe SMART/Health log without `CAP_SYS_ADMIN`, the owner
  said: "grant that permission. SMART health for NVMe is important".
- `hc-storage-probe` now holds `CAP_SYS_RAWIO` and `CAP_SYS_ADMIN` (bounding and ambient), and its AppArmor
  profile allows exactly `sys_rawio` and `sys_admin`. The broad uses of `CAP_SYS_ADMIN` stay blocked by the
  unit's system-call filter (`@mount`, `@module`, `@swap`, `@reboot`, `@raw-io`, `@clock`, `@debug`),
  `RestrictNamespaces=`, `ProtectKernel*`, no network, read-only devices and AppArmor `deny mount`.


## HomeControl manages Docker Compose itself; container app store (owner, 2026-12-18)

- Request (owner): "instead of relying on an API to another docker manager, do a local Docker Compose docker
  manager with a docker networks manager and add a Docker "app store" that links to Awesome Docker and Awesome
  Docker Compose for the "apps" and a wizard that walks you through installing them". Follow-up: "add as many
  3rd party links as possible to the "app store" like compose templates", a service that pulls in new compose
  files, and publisher groups "like linuxserver and binhex".
- Decision (owner): **"Replace the 11-12 decision"**. The 2026-11-12 rule (defer Compose edits and lifecycle to
  Arcane or Dockhand when detected; HomeControl Compose is a fallback with no feature parity) no longer applies.
- What replaces it:
  - HomeControl is the primary local Docker Compose manager: projects, containers, images, volumes and a
    Docker networks manager, through the broker. `hc-api` still never joins the `docker` group.
  - A container app store: a catalog of third-party templates and link lists, and an install wizard.
  - Provenance still decides who writes a project (M10 rule in `docs/project/05-FEATURE-CATALOG.md`). Projects
    created by HomeControl are HomeControl-owned. Projects that Arcane, Dockhand, Komodo or a Git reconciler
    already own are listed and can be explicitly adopted; they are never edited without adoption. Manager API
    adapters (for example `arcanediscovery`) stay as optional connections, not as the default path.
  - Still out of scope: Git-sync, Restic, Grype/Trivy, multi-remote Docker hosts, visual graph,
    in-container file browser.
- Other managers (owner): "if the user wants to run arcane/dockhand/komodo they can but let the Homelab Control
  tool act as the docker manager". HomeControl does not detect a manager and step aside.
- Daemon mode (owner): "Rootful by default but give the option to setup rootless". The broker talks to the
  system daemon (`/var/run/docker.sock`) by default; a guided rootless setup is an option. This replaces the
  rootless-only constraint in `composediscovery/docker.go` for the M12 manager.
- Catalog (owner): "Catalog is fine". The proposed catalog design is approved: HomeControl's own curated
  templates, imported third-party template sources (for example linuxserver.io, binhex, Portainer and app-store
  repositories) where their licenses allow it, link-only listings (Awesome Docker, Awesome Compose and similar)
  where they do not, and a scheduled job that rebuilds a signed catalog index from the sources. Nothing from a
  source installs without the wizard and an explicit confirmation.
- Timing (owner): "As for timing, it is your pick." Chosen: M12 starts now, before the M10 proxy write slices,
  because proxy writes are safest on HomeControl-owned projects. M10 read-only work continues in parallel.
- WebUI (owner): "dont worry about building the webui. I will let claude design handle that after you are ready".
  M12 delivers the API, OpenAPI contract and tests; screens are built separately against it.
- LinuxServer.io (owner): "in short, they do not care they just ask that if you fork their images that you update
  the branding", citing https://docs.linuxserver.io/misc/support-policy/#unsupported-and-known-to-be-broken and
  https://docs.linuxserver.io/general/container-branding/. The `lsio-api` source no longer waits on terms.
  HomeControl uses upstream images unchanged, never sets `init` or `entrypoint` on them, and tells users that
  LinuxServer.io does not support containers created by management tools.
- Presets (owner): "the wizard should look at the variables in container templates or compose that can be matched
  against presets that can be reused like PUID/PGID, Timezone, config locations etc." Design: host-wide presets
  (identity, timezone, appdata and data roots, network, proxy, restart) matched to template variables; see
  "Presets and variable matching" in the M12 design.
- Onboarding (owner): "it could be part of the docker onboarding. defining the container config storage location,
  user and group IDs, location of the compose file storage, etc." Presets are set in a first-run Docker
  onboarding flow; see "Docker onboarding" in the M12 design.
- Uniform volumes (owner): "wherever possible, make the volume assignments uniform ie /data/media across containers
  ie *arr apps so that users dont have to do location matching/overides etc." Design: one `dataRoot` mounted at
  `/data` in every media-family container with a standard tree; see "Uniform data layout" in the M12 design.
- Directory picker (owner): "or in the wizard provide a file browser type dropdown for selecting the local directory
  sort of thing." Every path field in onboarding and the wizard uses a directory picker backed by a
  directories-only confined listing; see "Directory picker (API)" in the M12 design.
- Ownership (owner): "Let HomeControl run Chown and Chmod now that it is handling Docker locally", then "it is a
  server manager after all". `chown`/`chmod` is a general file manager write (`files.permissions.plan/apply`,
  `files.write`) on any path inside the configured file manager roots, planned, confirmed and audited; Docker
  onboarding, the wizard and project view use it. Replaces the "never runs chmod or chown" rule in
  `docs/dev/CONTAINER-IDENTITY.md`.
- Fix permissions tool (owner): "maybe add a utility option under tools to "fix permissions" on storage locations
  like container configs or media like how unraid can fix permissions (docker safe perms etc)". Design: Tools →
  Fix permissions with check-then-fix profiles; see "Tools → Fix permissions" in the M12 design. Follow-up (owner):
  "it should fix the permissions/owner on config folders too. since a common issue is that a container directory
  gets made with root:root instead of the configured puid:pgid". The default profile re-owns root-owned config
  folders to each service's PUID:PGID, and HomeControl pre-creates bind-mount folders with that owner before `up`.
- Implementation (owner): "go ahead and do the work". M12 implementation and isolated testing are authorized in the
  phase order of the M12 design, one pull request per phase, each with Graphify review and Debian/Ubuntu VM
  evidence before it is called complete.
- UI hints (owner): "be sure to leave hints for Claude Design so that it can make the UI properly that matches the
  features". Every M12 phase pull request updates `docs/m12/UI-HANDOFF.md`: screens, the API calls and fields
  behind them, loading/empty/error/forbidden/unavailable states, confirmation flows, HCIS components to use, and
  what is not available yet.
- Docker install source (owner): "add the docker apt repo as the primary source." Docker's apt repository is the
  primary source for Docker Engine and Compose, distribution packages the fallback. Key verified 2026-12-18:
  fingerprint `9DC8 5822 9FC7 DD38 854A E2D8 8D81 803C 0EBF CD88`, signing subkey
  `D330 6A01 8370 199E 527A E799 7EA0 A9C3 F273 FCD8`; `trixie` and `resolute` `InRelease` good signatures. This is
  the first approved third-party repository (ADR 0015) and authorizes package writes only for the Docker packages
  listed in the M12 design ("Installing Docker"). It narrows the 2026-11-21 "packages stay out" rule for those
  packages only.
- GPUs (owner): "add a gpu driver installer that also handles docker stuff i.e cuda/amd/intel docker stuff and if
  they have a gpu for stuff like encodes/ai etc factor that into the compose stuff." Design: "GPU drivers and GPU
  containers" in the M12 design, phase M12-7. NVIDIA Container Toolkit repository key verified 2026-12-18:
  `C95B 321B 61E8 8C18 09C4 F759 DDCA E044 F796 ECB0` (matches the owner's MediaMouse keyring); enrolled as the
  second third-party source for `nvidia-container-toolkit` and its `libnvidia-container` packages only. No AMD,
  Intel or CUDA repository is added.
- Vendor repositories (owner): "the nvidia repo is fine. if proper support requires the manufacturer repo, add it."
  Distribution packages first; a manufacturer repository is added when the distribution cannot properly support
  the hardware or feature, decided from a reviewed GPU-generation table. First case: NVIDIA's CUDA repository for
  the driver on Debian 13 (Debian has 550; RTX 50-series needs ≥ 570), key `0218 2E60 104F CDC2 6EAE 1B85 97A5 D4CB
  8793 F200` verified 2026-12-18, driver packages only.
- Ubuntu interim releases (owner): "add support for .10 ubuntu releases". The current Ubuntu interim release (26.10
  `stonking` today, the owner's MediaMouse release) is a supported target alongside the LTS releases and Debian.
- Not decided here: which sources are enabled first; each is enabled in the pull request that adds its translator,
  after its license is re-checked. Design: `docs/m12/APP-STORE-AND-COMPOSE-MANAGER.md` and proposed ADR 0017. This entry does not
  authorize any Docker write; each write keeps its ADR 0011 review.

## Disks are shown by their label serial (owner, 2026-12-21)

- Owner: "The Disk identity should always be shown as the Serial number to the user. Disk-by-ID Serial. WWN may be
  the preferred method but HDDs rarely have the WWN clearly printed on the leading edge of the drive but they do
  have the SN."
- Applied in HC-016: the persistent key stays WWN, then NVMe namespace UUID, then serial (unchanged). Every place that
  names a disk to a person shows the serial printed on its label: the device serial, else the NVMe controller
  serial. Bay assignments record that serial when a drive is assigned (state migration 5), so a missing drive is
  still named by it; replacement plans and the guided drive swap name disks by it.
- NVMe drives (owner, 2026-12-21: "for NVMe drives, use whatever identifier works. Probably Make and Model and
  slot", "unless we are talking about U.2/U.3 drives. those probably do have serials"): an NVMe drive without a
  serial of its own is shown as controller model · PCI slot (the firmware's slot name from sysfs `bus/pci/slots`,
  else the PCI address) · controller serial. A replacement is confirmed with the controller serial only when no
  other disk in the observation shares it (one namespace on the controller); otherwise review refuses before a
  token is issued. The confirmation value is bound into the review digest.
- Not in HC-016: a motherboard slot map ("scan the motherboard to determine the number of slots ... display a
  virtual motherboard"). It needs the SMBIOS System Slots table (type 9), which only root can read, so it is a new
  read-only broker operation with its own review.
- The Storage page's former Serial/ID ↔ WWN display choice was removed at the owner's request (2026-12-21, "yes"
  to removing it): drives are always shown by serial; the WWN remains listed among the corroborating identifiers.
  A browser's old `hc.storage.drive-label.v1` value is ignored.

## Authentication: system accounts only (2026-12-21)

Owner, verbatim:
- "For authentication stuff.... don't make new accounts just for the control UI. Rely on the accounts already
  on the system. The only account creation should be for making new system users/groups and assigning groups to
  them. Basic stuff. nothing fancy like how Cockpit and Webmin do it."
- "no OIDC etc."
- "build in a sudo password prompt to run the task", then the option "Full auth rework (Recommended)".
- "to get this app finished (to a usable state, additional polishing can come after), we are going to tackle this
  one module at a time. Complete one entire module, then the next etc."

- "assume that sudo accounts are the default" and "ubuntu defaults to sudo not root": the administrator is an
  ordinary account in the `sudo` group (the Ubuntu installer default; on Debian, when no root password is set at
  install). The sudo password prompt asks for the signed-in user's own password.
- "only if the root account is enabled (like on debian) can logging in as root work but is warned against if
  someone does": root signs in only while its account is enabled (a locked root, Ubuntu's default, is refused by
  the password check); the session is flagged, the UI warns and the audit log records it.

Recorded as [ADR 0018](../adr/0018-system-account-login.md). The auth module comes in two pull requests:
1. sign-in with sudo-capable system accounts, the sudo password prompt for disruptive changes, removal of the
   app accounts (`users.json`, `hlctl user`) and of OIDC;
2. basic creation of system users and groups and group membership, through plan → confirm → execute with the
   sudo password prompt (each write keeps its own ADR 0011 review).

## Storage module completion; storage writes use the sudo password (owner, 2026-12-21)

- The owner issued the Storage Completion Directive (with Figma MCP and UXKIN amendments): finish the whole
  Storage module (disks, HBA and bays, SMART, partitions, filesystems, ZFS, native LVM2 RAID6 with SSD
  caching, mdadm, Btrfs, MergerFS, SnapRAID, mixed-capacity planning, replacement, expansion, migration,
  external storage, file manager, regex and fuzzy bulk rename, backup and restore) to owner acceptance.
- Authorization (owner, verbatim): **"storage writes will rely on the sudo from before"**. Storage write
  operations are authorized for implementation and disposable-VM testing, and each is gated by the sudo
  password step-up (ADR 0018), in place of a separate per-capability authorization gate. This lifts the
  2026-11-21 "storage writes ... stay out" for storage.
- Unchanged: ADR 0011 (broker-issued plan, explicit confirmation, step-up, journal, audit), typed broker
  operations with closed argument grammars, stable identities, protected-device refusal, no shell and no
  expert free-form commands. Destructive tests only on disposable VMs with virtual disks; never on host
  disks or the `tank` pool. Production activation and stable release remain owner acceptance.
- Council agents are not reachable from Claude sessions. The owner said: "for the council agents, just
  record stuff in a file they can read on the repo" (`docs/storage/COUNCIL.md`).
