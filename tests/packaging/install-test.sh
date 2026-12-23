#!/usr/bin/env bash

# SPDX-FileCopyrightText: 2026 The Homelab Control Authors
#
# SPDX-License-Identifier: GPL-3.0-or-later

# Distro-agnostic package install test for containers WITHOUT systemd as
# PID 1 (CI distro matrix). Installs the package with the native tool, runs the
# broker and API by hand, checks behaviour (including "systemd not running"
# handling), then removes the package. Disposable containers only.
#
# Usage: install-test.sh <package.(deb|rpm|pkg.tar.zst)>
set -euo pipefail
pkg=${1:?package}
[ "$(id -u)" -eq 0 ] || { echo "run as root in a disposable container"; exit 1; }
[ -e /etc/hc-disposable ] || { echo "refusing: touch /etc/hc-disposable to confirm a disposable host"; exit 1; }
n_pass=0; n_fail=0
# In GitHub Actions, failures are also emitted as annotations (readable via the
# checks API even where raw job logs are not). %0A is the annotation newline.
gha() { if [ -n "${GITHUB_ACTIONS:-}" ]; then echo "::error title=install-test ${HC_DISTRO:-}::$*"; fi; }
logtail() { for f in "$@"; do [ -s "$f" ] && printf '%s:%%0A%s%%0A' "$f" "$(tail -n 15 "$f" | sed ':a;N;$!ba;s/\n/%0A/g')"; done; }
on_exit() {
  rc=$?
  if [ "$rc" -ne 0 ]; then gha "exit $rc%0A$(logtail /tmp/install.log /tmp/api.log /tmp/broker.log)"; fi
}
trap on_exit EXIT
check() { if [ "$2" = "$3" ]; then echo "PASS  $1 ($3)"; n_pass=$((n_pass+1)); else echo "FAIL  $1 (want $2, got $3)"; gha "FAIL $1 (want $2, got $3)"; n_fail=$((n_fail+1)); fi; }
code() { curl -s -o /dev/null -w '%{http_code}' "$@" || true; }
echo "== $(grep -m1 ^PRETTY_NAME= /etc/os-release | cut -d'"' -f2)"
case "$pkg" in
  # apt resolves Depends (e.g. adduser, absent from current minimal images) as a user's install would.
  *.deb) apt-get install -y "$(realpath "$pkg")" 2>&1 | tee /tmp/install.log; remove() { dpkg -P homelab-control; } ;;
  *.rpm)
    if grep -Eq '^ID="?fedora"?$' /etc/os-release; then
      # Use Fedora's native local-package path (also resolves dependencies).
      # Phase 1 CI RPMs are unsigned: DNF may skip local OpenPGP checks by
      # default. This is installation coverage, not signature verification;
      # do not override an administrator's configured verification policy.
      dnf install -y "$(realpath "$pkg")" 2>&1 | tee /tmp/install.log
    else
      rpm -Uvh "$pkg" 2>&1 | tee /tmp/install.log
    fi
    remove() { rpm -e homelab-control; }
    ;;
  *.pkg.tar.zst) pacman -U --noconfirm "$pkg" 2>&1 | tee /tmp/install.log; remove() { pacman -Rns --noconfirm homelab-control; } ;;
  *) echo "unknown package type"; exit 2 ;;
esac
check "service user created" homelab-control "$(getent passwd homelab-control | cut -d: -f1)"
check "config dir mode/group" "750 homelab-control" "$(stat -c '%a %G' /etc/homelab-control)"
check "broker binary installed" 1 "$([ -x /usr/lib/homelab-control/hc-broker ] && echo 1 || echo 0)"
check "storage probe helper installed, marker packaged" "1 1" "$([ -x /usr/lib/homelab-control/hc-storage-probe ] && echo 1 || echo 0) $([ -e /etc/homelab-control/storage-probe.enabled ] && echo 1 || echo 0)"
check "mergerfs apply helper installed, marker packaged" "1 1" "$([ -x /usr/lib/homelab-control/hc-mergerfs-apply ] && echo 1 || echo 0) $([ -e /etc/homelab-control/mergerfs-apply.enabled ] && echo 1 || echo 0)"
check "mergerfs marker owner/mode" "640 root:homelab-control" "$(stat -c '%a %U:%G' /etc/homelab-control/mergerfs-apply.enabled)"
units=10
case "$pkg" in *.deb) units=24 ;; esac  # Debian/Ubuntu also ship the APT settings, live firewall, drive replacement, storage write, network probe, Docker probe, Docker Compose and ownership helper units.
check "units installed" "$units" "$(find /usr/lib/systemd/system -maxdepth 1 -type f -name 'homelab-control*' | wc -l)"
aa=0
[ -f /usr/lib/systemd/system/homelab-control-mergerfs-apply@.service.d/apparmor.conf ] && aa=1
case "$pkg" in
  *.deb) check "mergerfs apparmor drop-in" 1 "$aa"
    check "apt apply helper installed, marker packaged, drop-in" "1 1 1" "$([ -x /usr/lib/homelab-control/hc-apt-apply ] && echo 1 || echo 0) $([ -e /etc/homelab-control/apt-apply.enabled ] && echo 1 || echo 0) $([ -f /usr/lib/systemd/system/homelab-control-apt-apply@.service.d/apparmor.conf ] && echo 1 || echo 0)"
    check "apt marker owner/mode" "640 root:homelab-control" "$(stat -c '%a %U:%G' /etc/homelab-control/apt-apply.enabled)"
    check "apt apply socket not enabled by the package" disabled "$(systemctl is-enabled homelab-control-apt-apply.socket 2>/dev/null || true)"
    check "net probe helper installed, marker packaged" "1 1" "$([ -x /usr/lib/homelab-control/hc-net-probe ] && echo 1 || echo 0) $([ -e /etc/homelab-control/net-probe.enabled ] && echo 1 || echo 0)"
    check "net probe marker owner/mode" "640 root:homelab-control" "$(stat -c '%a %U:%G' /etc/homelab-control/net-probe.enabled)"
    check "net probe socket not enabled by the package" disabled "$(systemctl is-enabled homelab-control-net-probe.socket 2>/dev/null || true)"
    check "docker probe helper installed, marker packaged" "1 1" "$([ -x /usr/lib/homelab-control/hc-docker-probe ] && echo 1 || echo 0) $([ -e /etc/homelab-control/docker-probe.enabled ] && echo 1 || echo 0)"
    check "docker probe marker owner/mode" "640 root:homelab-control" "$(stat -c '%a %U:%G' /etc/homelab-control/docker-probe.enabled)"
    check "docker probe socket not enabled by the package" disabled "$(systemctl is-enabled homelab-control-docker-probe.socket 2>/dev/null || true)"
    check "docker compose helper installed, marker packaged" "1 1" "$([ -x /usr/lib/homelab-control/hc-docker-compose ] && echo 1 || echo 0) $([ -e /etc/homelab-control/docker-compose.enabled ] && echo 1 || echo 0)"
    check "docker compose marker owner/mode" "640 root:homelab-control" "$(stat -c '%a %U:%G' /etc/homelab-control/docker-compose.enabled)"
    check "docker compose socket not enabled by the package" disabled "$(systemctl is-enabled homelab-control-docker-compose.socket 2>/dev/null || true)"
    check "files perms helper installed, marker packaged" "1 1" "$([ -x /usr/lib/homelab-control/hc-files-perms ] && echo 1 || echo 0) $([ -e /etc/homelab-control/files-perms.enabled ] && echo 1 || echo 0)"
    check "files perms marker owner/mode" "640 root:homelab-control" "$(stat -c '%a %U:%G' /etc/homelab-control/files-perms.enabled)"
    check "files perms socket not enabled by the package" disabled "$(systemctl is-enabled homelab-control-files-perms.socket 2>/dev/null || true)"
    check "storage replace helper installed, marker packaged" "1 1" "$([ -x /usr/lib/homelab-control/hc-storage-replace ] && echo 1 || echo 0) $([ -e /etc/homelab-control/storage-replace.enabled ] && echo 1 || echo 0)"
    check "storage replace socket not enabled by the package" disabled "$(systemctl is-enabled homelab-control-storage-replace.socket 2>/dev/null || true)"
    check "storage write helper installed, marker packaged" "1 1" "$([ -x /usr/lib/homelab-control/hc-storage-apply ] && echo 1 || echo 0) $([ -e /etc/homelab-control/storage-apply.enabled ] && echo 1 || echo 0)"
    check "storage write marker owner/mode" "640 root:homelab-control" "$(stat -c '%a %U:%G' /etc/homelab-control/storage-apply.enabled)"
    check "storage write socket not enabled by the package" disabled "$(systemctl is-enabled homelab-control-storage-apply.socket 2>/dev/null || true)" ;;
  *) check "mergerfs apparmor drop-in absent" 0 "$aa" ;;
esac
check "retention worker installed" 1 "$([ -x /usr/bin/hc-audit-retention ] && echo 1 || echo 0)"
check "retention settings owner/mode" "640 root:homelab-control" "$(stat -c '%a %U:%G' /etc/homelab-control/audit-retention.conf)"
if command -v systemctl >/dev/null 2>&1; then
  check "retention timer enabled on install" enabled "$(systemctl is-enabled homelab-control-audit-retention.timer 2>/dev/null || true)"
else
  echo "SKIP  retention timer enablement (no systemctl in this image)"
fi

pw="ci-$(head -c 9 /dev/urandom | od -An -tx1 | tr -d ' \n')"
# ADR 0018: sign-in uses system accounts checked by the broker (unix_chkpwd).
here=$(cd "$(dirname "$0")" && pwd)
HC_SMOKE_PW="$pw" "$here/../systemd/smoke-user.sh"
HC_SMOKE_USER=hcplain HC_SMOKE_ADMIN=0 HC_SMOKE_PW="$pw" "$here/../systemd/smoke-user.sh"
install -d -m 0755 /run/homelab-control
install -d -m 0700 -o homelab-control -g homelab-control /var/log/homelab-control
# What StateDirectory= does under systemd (this test runs without systemd as PID 1).
install -d -m 0700 -o homelab-control -g homelab-control /var/lib/homelab-control
/usr/lib/homelab-control/hc-broker -audit-log /tmp/broker-audit.jsonl >/tmp/broker.log 2>&1 &
bpid=$!
for _ in $(seq 50); do [ -S /run/homelab-control/broker.sock ] && break; sleep 0.1; done
check "dev socket owner/mode" "660 root:homelab-control" "$(stat -c '%a %U:%G' /run/homelab-control/broker.sock)"
runuser -u homelab-control -- hc-api -listen 127.0.0.1:9180 -dev-insecure-http \
  -state-db /var/lib/homelab-control/state.db >/tmp/api.log 2>&1 &
apid=$!
trap 'kill $apid $bpid 2>/dev/null || true; on_exit' EXIT
for _ in $(seq 50); do curl -fsS http://127.0.0.1:9180/api/v1/health >/dev/null 2>&1 && break; sleep 0.1; done
b=http://127.0.0.1:9180; jar=$(mktemp)
check "health" 200 "$(code $b/api/v1/health)"
check "login with a wrong password refused" 401 "$(code -H "Origin: $b" -H 'Content-Type: application/json' -d '{"username":"admin","password":"not-the-password"}' $b/api/v1/auth/login)"
check "login of a non-sudo account refused" 401 "$(code -H "Origin: $b" -H 'Content-Type: application/json' -d "{\"username\":\"hcplain\",\"password\":\"$pw\"}" $b/api/v1/auth/login)"
check "login of root (locked, wrong password) refused" 401 "$(code -H "Origin: $b" -H 'Content-Type: application/json' -d "{\"username\":\"root\",\"password\":\"$pw\"}" $b/api/v1/auth/login)"
check "login" 200 "$(code -c "$jar" -H "Origin: $b" -H 'Content-Type: application/json' -d "{\"username\":\"admin\",\"password\":\"$pw\"}" $b/api/v1/auth/login)"
check "overview" 200 "$(code -b "$jar" $b/api/v1/host/overview)"
caps=$(curl -s -b "$jar" $b/api/v1/capabilities || true)
check "broker reachable by service user" 1 "$(grep -c '"broker":{"status":"available"' <<<"$caps" || true)"
check "services reported unsupported without systemd" 1 "$(grep -c '"id":"services"[^}]*"status":"unsupported"' <<<"$caps" || true)"
check "hardware endpoint" 200 "$(code -b "$jar" $b/api/v1/hardware)"
check "hardware identity via broker" 1 "$( (curl -s -b "$jar" $b/api/v1/hardware || true) | grep -c '"identity":{"status":"ok"' || true)"
check "broker audit written" 1 "$([ -s /tmp/broker-audit.jsonl ] && echo 1 || echo 0)"
n_verify=$(grep -c '"detail":"auth.verify user=' /tmp/broker-audit.jsonl || true)
check "broker audit records auth.verify without the password" "yes 0" "$([ "${n_verify:-0}" -ge 1 ] && echo yes || echo "no:${n_verify:-0}") $(grep -c -- "$pw" /tmp/broker-audit.jsonl || true)"
check "sessions endpoint (persistent)" 1 "$( (curl -s -b "$jar" $b/api/v1/auth/sessions || true) | grep -c '"persistent":true' || true)"
check "state database private to the service user" "600 homelab-control" "$(stat -c '%a %U' /var/lib/homelab-control/state.db)"
kill $apid $bpid 2>/dev/null || true; wait 2>/dev/null || true
# What the timer's service does (no systemd here): as the service user, with the packaged settings file.
install -d -m 0700 -o homelab-control -g homelab-control /var/lib/homelab-control/audit-archive
check "retention dry run as the service user" 0 "$(runuser -u homelab-control -- hc-audit-retention run --dry-run >/tmp/retention.log 2>&1; echo $?)"
check "retention run as the service user" 0 "$(runuser -u homelab-control -- hc-audit-retention run >>/tmp/retention.log 2>&1; echo $?)"
check "retention verify" 0 "$(runuser -u homelab-control -- hc-audit-retention verify >>/tmp/retention.log 2>&1; echo $?)"
check "retention refuses to run as root" 1 "$(hc-audit-retention run >/dev/null 2>&1; echo $?)"
check "API audit chain in the state database verifies" 0 "$(hlctl audit verify --db /var/lib/homelab-control/state.db >/dev/null 2>&1; echo $?)"
remove
check "package removed" 0 "$([ -e /usr/bin/hc-api ] && echo 1 || echo 0)"
echo "install-test: $n_pass passed, $n_fail failed"
[ "$n_fail" -eq 0 ]
