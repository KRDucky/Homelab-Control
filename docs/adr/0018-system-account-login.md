# ADR-0018: System-account login and sudo-password step-up

**Status:** Accepted 2026-12-21 (owner direction; implementation awaiting review and VM acceptance)
**Date:** 2026-12-21
**Deciders:** Project owner
**Supersedes:** the account part of ADR 0002 (local `users.json` accounts) and `docs/security/OIDC-SSO.md`.
ADR 0002 sessions, CSRF, throttling, transport and audit are unchanged. ADR 0011 step-up keeps its
window and rules; only the password check changes.

## Owner direction (2026-12-21, verbatim)
- "For authentication stuff.... don't make new accounts just for the control UI. Rely on the accounts
  already on the system. The only account creation should be for making new system users/groups and
  assigning groups to them. Basic stuff. nothing fancy like how Cockpit and Webmin do it."
- "no OIDC etc."
- "build in a sudo password prompt to run the task" — chosen option: "Full auth rework": log in with
  system accounts, privileged tasks ask for the sudo password, remove the app-only accounts and OIDC;
  basic system user/group creation and group membership follow in the same module.

## Decision
1. **Who can log in:** a local system account (from `/etc/passwd`) that
   - is not `root` and has a UID ≥ 1000,
   - has a login shell (not `nologin` or `false`),
   - is listed as a member of the `sudo` or `admin` group (the groups Debian and Ubuntu grant sudo
     to). Only an explicit member listing counts (`usermod -aG sudo`, the Ubuntu installer), not a
     primary group: a primary group is usually the user's private group, and an account named
     `admin` must not qualify through its own group `admin` (Debian's sudoers does not grant
     `%admin`; found by the e2e test during implementation),
   - has a correct, unlocked, unexpired password.
   Such an account is an administrator and receives every scope.

   **root:** the account named `root` (UID 0, login shell) may also sign in, but only while the root
   account is enabled. A locked root (Ubuntu's default, `!` or `*` in shadow) fails the password
   check. The default administrator is an ordinary sudo account; a root sign-in is flagged in the
   session (`root_account`), the UI shows a standing warning, and the audit log records it. Other
   UID-0 names (such as `toor`) are refused. Owner, 2026-12-21: "only if the root account is enabled
   (like on debian) can logging in as root work but is warned against if someone does". Scopes stay as the server-side
   route contract and for tests; there is no per-user scope list any more.
2. **How the password is checked:** a new broker operation `auth.verify` (root-exec) runs the
   distribution's own PAM helper `unix_chkpwd` (package `libpam-modules-bin`, priority required on
   Debian and Ubuntu) twice through closed root templates: `unix_chkpwd <user> nonull` with the
   password on stdin, then `unix_chkpwd <user> chkexpiry`. The broker applies rule 1 itself before and
   independently of hc-api, and answers only "accepted" or "refused". The op has a 10 s timeout, a
   600 ms minimum answer time, a broker-wide limit of 30 calls a minute and its own admission class
   (2 at a time). Go stays standard-library only; there is no cgo PAM binding.
3. **Sudo-password step-up:** the existing step-up (`POST /api/v1/auth/step-up`, ADR 0011 §3) calls
   the same `auth.verify`. The UI asks for "your sudo password". With the Debian/Ubuntu sudoers
   default that is the account password, and the account must still be an administrator.
4. **Per-request re-check:** hc-api re-reads the account (UID, shell, groups) from `/etc/passwd` and
   `/etc/group` on each request, cached for 10 seconds, and ends sessions of accounts that no longer
   qualify. Lock and expiry are re-checked at the next login or step-up.
5. **Removed:** `/etc/homelab-control/users.json`, the PBKDF2 store, `hlctl user …`, the `-users-file`
   flag, OIDC (`internal/oidclogin`, `/api/v1/auth/oidc*`, `-oidc-config`) and the login page's
   single-sign-on button. With OIDC go its third-party Go modules (`github.com/coreos/go-oidc/v3`,
   `github.com/go-jose/go-jose/v4`, `golang.org/x/oauth2`), removed from `go.mod`, the ADR 0006
   allowlist, the SBOM and the notices. An upgrade leaves an old `users.json` in place (unread);
   purge removes it. hc-api now requires a broker socket.
6. **Tests without root:** the unprivileged CI e2e cannot run the root broker. It uses a test-only
   stand-in (`tests/integration/fake_broker.py`, never packaged) that answers `auth.verify` from
   fixture accounts, and hc-api's `-dev-etc-dir` flag, accepted only with `-dev-insecure-http` on a
   loopback address, which points the per-request re-check at fixture `passwd`/`group` files. The Go
   API tests use an in-memory `auth.Accounts` (`internal/auth/authtest`) that still gives accounts
   partial scope lists, so every route's scope denial stays tested.

## Secret handling
- The password crosses one local, peer-authenticated Unix socket (hc-api → broker, ADR 0008) inside
  the request frame and reaches `unix_chkpwd` on stdin. It is never in argv, environment, logs, audit
  records, the operation journal or error messages. ADR 0011 §3's "the password never leaves hc-api"
  is amended accordingly.
- `auth.verify` takes no plan token and writes nothing. Its broker audit record names the user only.

## Limits
- Accounts from LDAP/SSSD or other NSS sources are not supported: only `/etc/passwd`, `/etc/group`
  and `/etc/shadow` (via `unix_chkpwd`). PAM 2FA modules are not consulted.
- Fedora/openSUSE/Arch (`wheel`) are out of scope for this release (owner 2026-11-20).
- A compromised hc-api can already act as any administrator (ADR 0011 "limits"); it can also now
  submit password guesses to the broker, which rate-limits `auth.verify` itself.

## Acceptance criteria (from docs/security/PAM-AUTH-DEFERRED.md, adapted)
1. An account outside `sudo`/`admin` is refused with the correct password; inside, it logs in with
   every scope.
2. Fail closed: broker unavailable, `unix_chkpwd` missing or failing → login and step-up refused and
   audited; never "allow".
3. Locked (`passwd -l`), expired and `nologin`/`false`-shell accounts are refused.
4. UIDs below 1000 are refused, except `root` while its account is enabled: that sign-in works, is
   flagged `root_account`, warned against in the UI and audited. A locked root is refused.
5. The password is not in argv, environment, logs, audit, journal or broker errors (tested by grep in
   unit tests and on the VM).
6. The hc-api login throttle runs before the broker call; the broker rate-limits `auth.verify`.
7. Only the hc-api peer can call the broker (existing peer check).
8. Unknown user and wrong password take the same minimum time and give the same answer.
9. Removing an account from `sudo` ends its sessions within the re-check interval.
10. Installed-build validation on disposable Debian 13 and Ubuntu 26.04 VMs, reads and failures.
