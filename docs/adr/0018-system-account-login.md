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
   - is listed as a member of the `sudo` group, the group Debian's and Ubuntu's sudoers grant.
     Ubuntu's legacy `%admin` is not accepted: Debian's sudoers does not grant it, and a group of
     that name can exist for other reasons (independent review). Only an explicit member listing
     counts (`usermod -aG sudo`, the Ubuntu installer), not a primary group: a primary group is
     usually the user's private group (found by the e2e test with an account named `admin`),
   - has a correct, unlocked, unexpired password.
   Such an account is an administrator and receives every scope. Scopes stay as the server-side
   route contract and for tests; there is no per-user scope list any more.

   **root:** the account named `root` (UID 0, login shell) may also sign in, but only while the root
   account is enabled. A locked root (Ubuntu's default, `!` or `*` in shadow) fails the password
   check. The default administrator is an ordinary sudo account; a root sign-in is flagged in the
   session (`root_account`), the UI shows a standing warning, and the audit log records it. Other
   UID-0 names (such as `toor`) are refused. Owner, 2026-12-21: "only if the root account is enabled
   (like on debian) can logging in as root work but is warned against if someone does".
2. **How the password is checked:** a new broker operation `auth.verify` (root-exec) runs the
   distribution's own PAM helper `unix_chkpwd` (package `libpam-modules-bin`, priority required on
   Debian and Ubuntu) twice through closed root templates: `unix_chkpwd <user> nonull` with the
   password on stdin, then `unix_chkpwd <user> chkexpiry`. The broker applies rule 1 itself before and
   independently of hc-api, and answers only "accepted" or "refused". The op has a 10 s timeout, a
   600 ms minimum answer time and its own admission class (2 at a time; hc-api admits 2 sign-ins at
   once to match). After the cheap account check, password checks are limited to 20 a minute per
   account and 60 a minute broker-wide, so names that are not administrators use up neither limit.
   Go stays standard-library only; there is no cgo PAM binding.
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
- `auth.verify` takes no plan token and writes nothing. Its broker audit record names the user and the outcome class
  (`result=accepted`, `result=password`…), never the password.

## Limits
- Accounts from LDAP/SSSD or other NSS sources are not supported: only `/etc/passwd`, `/etc/group`
  and `/etc/shadow` (via `unix_chkpwd`). PAM 2FA modules are not consulted.
- Fedora/openSUSE/Arch (`wheel`) are out of scope for this release (owner 2026-11-20).
- A compromised hc-api can already act as any administrator (ADR 0011 "limits"); it can also now
  submit password guesses to the broker, which rate-limits `auth.verify` itself.

## Known limitations (accepted)
- **root sessions after locking root:** the per-request re-check reads `/etc/passwd` and
  `/etc/group` only (hc-api cannot read `/etc/shadow`). `passwd -l root` stops new root sign-ins
  but not open root sessions; end them on the Sessions page, or set root's shell to `nologin`,
  which the re-check sees within 10 seconds. The same holds for locking any account; for other
  accounts removing them from `sudo` is the lever.
- **PAM policy:** running as root, `unix_chkpwd` checks the password hash directly. PAM modules
  such as `pam_securetty`, `pam_access` and `/etc/nologin` are not applied, also for root.
- **Timing:** every answer takes at least 600 ms. On a slow machine a yescrypt check can take
  longer, so a real administrator name with a wrong password may answer later than an unknown
  name.
- **Recreated accounts:** sessions are bound to the account name. Deleting an account and
  creating a different sudo account with the same name keeps the old sessions; revoke them.
- **Upgrade:** the first start of this release ends every persisted session once (settings key
  `auth.system_accounts`), so a session of an old app-only account cannot continue as a system
  account of the same name. `-users-file` and `-oidc-config` are accepted and ignored with a log
  warning so an edited `hc-api.env` still starts.
- **Answers that are not wrong passwords:** an unreachable, busy or timed-out broker answers 503
  and does not count toward the lockout; an expired password (after the correct password) says so,
  at sign-in and at the sudo password prompt.
- **Passwords:** at most 511 bytes, which with the NUL terminator stays within `unix_chkpwd`'s
  MAXPASS of 512 (conservative). A password containing NUL is a counted wrong password and never
  reaches the broker; the broker refuses it too, before the account check and its limits.
- **Expired-password hint:** `password_expired` is answered only after the correct password, so it
  confirms that password for an expired account. Accepted: the attempt is still counted, and the
  person needs the hint to recover.
- **Unchecked answers:** only an unreachable, busy or timed-out broker answers 503 uncounted, and a
  broker that cannot run `unix_chkpwd` at all (missing, unsafe or not executable) or cannot read
  `/etc/passwd` or `/etc/group` says so for every name alike (both files are read whatever the
  name). A broker that cannot write its audit log withholds every result as unavailable, after
  the check ran: it reveals nothing, but the attempt is not counted by hc-api. Any other broker
  error, the broker's own rate limit, and a `unix_chkpwd` run that fails after the account check
  are ordinary counted refusals with the wrong-password answer. Only administrator names reach the
  broker's limits, so a distinct answer there would tell them apart (third review).
  During a guessing attack a real administrator may therefore see "invalid username or password",
  and those attempts count: five of them lock that name out from that address for 15 minutes. An
  attacker with many source addresses (about 60 keep one name's broker limit of 20 a minute full)
  can keep an administrator locked out for as long as the attack lasts. Recovery is to wait or
  block the source addresses; answering this case differently would reveal administrator names.
- **Saturation:** hc-api checks 2 passwords at a time and each answer takes at least 600 ms, shared
  by sign-in and the sudo password prompt. Many clients can keep both busy (503 `service_busy`);
  the hc-api throttle is per exact source address, so IPv6 privacy addresses make that cheaper.
- **Root handle:** `auth.verify` gets a root-exec handle restricted to its two `unix_chkpwd`
  templates. Its broker audit records the outcome class (`result=accepted`, `result=password`…).
- **Downgrade then upgrade:** the session reset runs once. Sessions of app-only accounts created
  after a downgrade survive a second upgrade; revoke them (or delete the `auth.system_accounts`
  setting before upgrading).
- **sudoers not read:** membership of `sudo` is taken as administrator. A host that removed `%sudo`
  from sudoers, or uses `Defaults rootpw`/`targetpw`, gets a "sudo password" prompt that checks the
  account's own password.
- **Account names:** only names matching `^[a-z_][a-z0-9_-]{0,31}$` can sign in. Names Debian and
  Ubuntu allow beyond that (dots, `--badname`, a trailing `$`) get the ordinary refusal.
- **Encoding:** passwords travel as JSON (UTF-8). A password set in a non-UTF-8 locale with bytes
  that are not valid UTF-8 cannot sign in.

## Acceptance criteria (from docs/security/PAM-AUTH-DEFERRED.md, adapted)
1. An account outside `sudo` is refused with the correct password; inside, it logs in with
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
