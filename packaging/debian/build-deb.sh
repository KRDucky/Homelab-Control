#!/usr/bin/env bash

# SPDX-FileCopyrightText: 2026 The Homelab Control Authors
#
# SPDX-License-Identifier: GPL-3.0-or-later

# Builds a development .deb (homelab-control) from ./build.
# Unsigned, not for distribution. See docs/packaging/PLAN.md.
set -euo pipefail
ver_in=${1:-0.0.0}
root=$(cd "$(dirname "$0")/../.." && pwd)
# Version mapping (SemVer prerelease -> 0.1.0~dev.1, commit ids -> 0.0.0+git.<id>): see the helper.
# shellcheck source=packaging/common/version-map.sh
. "$root/packaging/common/version-map.sh"
ver=$(hc_deb_version "$ver_in")
arch=$(dpkg --print-architecture)
stage=$(mktemp -d); chmod 0755 "$stage"; trap 'rm -rf "$stage"' EXIT
install -Dm0755 "$root/build/hc-api" "$stage/usr/bin/hc-api"
install -Dm0755 "$root/build/hlctl"  "$stage/usr/bin/hlctl"
install -Dm0755 "$root/build/hc-broker" "$stage/usr/lib/homelab-control/hc-broker"
install -Dm0755 "$root/build/hc-storage-probe" "$stage/usr/lib/homelab-control/hc-storage-probe"
install -Dm0755 "$root/build/hc-mergerfs-apply" "$stage/usr/lib/homelab-control/hc-mergerfs-apply"
install -Dm0755 "$root/build/hc-apt-apply" "$stage/usr/lib/homelab-control/hc-apt-apply"
install -Dm0755 "$root/build/hc-net-probe" "$stage/usr/lib/homelab-control/hc-net-probe"
install -Dm0755 "$root/build/hc-docker-probe" "$stage/usr/lib/homelab-control/hc-docker-probe"
install -Dm0755 "$root/build/hc-files-perms" "$stage/usr/lib/homelab-control/hc-files-perms"
install -Dm0755 "$root/build/hc-storage-replace" "$stage/usr/lib/homelab-control/hc-storage-replace"
install -Dm0755 "$root/build/hc-storage-apply" "$stage/usr/lib/homelab-control/hc-storage-apply"
install -Dm0755 "$root/build/hc-docker-compose" "$stage/usr/lib/homelab-control/hc-docker-compose"
install -Dm0755 "$root/build/hc-audit-retention" "$stage/usr/bin/hc-audit-retention"
install -Dm0644 "$root/packaging/common/homelab-control-broker.service" "$stage/usr/lib/systemd/system/homelab-control-broker.service"
install -Dm0644 "$root/packaging/common/homelab-control-broker.socket" "$stage/usr/lib/systemd/system/homelab-control-broker.socket"
install -Dm0644 "$root/packaging/common/homelab-control.service" "$stage/usr/lib/systemd/system/homelab-control.service"
install -Dm0644 "$root/packaging/common/homelab-control-storage-helper.service" "$stage/usr/lib/systemd/system/homelab-control-storage-helper.service"
install -Dm0644 "$root/packaging/common/homelab-control-storage-probe@.service" "$stage/usr/lib/systemd/system/homelab-control-storage-probe@.service"
install -Dm0644 "$root/packaging/common/homelab-control-storage-probe.socket" "$stage/usr/lib/systemd/system/homelab-control-storage-probe.socket"
install -Dm0644 "$root/packaging/common/homelab-control-mergerfs-apply@.service" "$stage/usr/lib/systemd/system/homelab-control-mergerfs-apply@.service"
install -Dm0644 "$root/packaging/common/homelab-control-mergerfs-apply.socket" "$stage/usr/lib/systemd/system/homelab-control-mergerfs-apply.socket"
install -Dm0644 "$root/packaging/debian/apparmor/usr.lib.homelab-control.hc-storage-probe" "$stage/etc/apparmor.d/usr.lib.homelab-control.hc-storage-probe"
install -Dm0644 "$root/packaging/debian/apparmor/usr.lib.homelab-control.hc-mergerfs-apply" "$stage/etc/apparmor.d/usr.lib.homelab-control.hc-mergerfs-apply"
install -Dm0644 "$root/packaging/debian/homelab-control-mergerfs-apply@.service.d/apparmor.conf" "$stage/usr/lib/systemd/system/homelab-control-mergerfs-apply@.service.d/apparmor.conf"
install -Dm0640 "$root/packaging/common/mergerfs-apply.enabled" "$stage/etc/homelab-control/mergerfs-apply.enabled"
install -Dm0644 "$root/packaging/common/homelab-control-apt-apply@.service" "$stage/usr/lib/systemd/system/homelab-control-apt-apply@.service"
install -Dm0644 "$root/packaging/common/homelab-control-apt-apply.socket" "$stage/usr/lib/systemd/system/homelab-control-apt-apply.socket"
install -Dm0644 "$root/packaging/debian/apparmor/usr.lib.homelab-control.hc-apt-apply" "$stage/etc/apparmor.d/usr.lib.homelab-control.hc-apt-apply"
install -Dm0644 "$root/packaging/debian/homelab-control-apt-apply@.service.d/apparmor.conf" "$stage/usr/lib/systemd/system/homelab-control-apt-apply@.service.d/apparmor.conf"
install -Dm0640 "$root/packaging/common/apt-apply.enabled" "$stage/etc/homelab-control/apt-apply.enabled"
install -Dm0640 "$root/packaging/common/storage-probe.enabled" "$stage/etc/homelab-control/storage-probe.enabled"
install -Dm0644 "$root/packaging/common/homelab-control-net-probe@.service" "$stage/usr/lib/systemd/system/homelab-control-net-probe@.service"
install -Dm0644 "$root/packaging/common/homelab-control-net-probe.socket" "$stage/usr/lib/systemd/system/homelab-control-net-probe.socket"
install -Dm0640 "$root/packaging/common/net-probe.enabled" "$stage/etc/homelab-control/net-probe.enabled"
install -Dm0644 "$root/packaging/common/homelab-control-docker-probe@.service" "$stage/usr/lib/systemd/system/homelab-control-docker-probe@.service"
install -Dm0644 "$root/packaging/common/homelab-control-docker-probe.socket" "$stage/usr/lib/systemd/system/homelab-control-docker-probe.socket"
install -Dm0640 "$root/packaging/common/docker-probe.enabled" "$stage/etc/homelab-control/docker-probe.enabled"
install -Dm0644 "$root/packaging/common/homelab-control-files-perms@.service" "$stage/usr/lib/systemd/system/homelab-control-files-perms@.service"
install -Dm0644 "$root/packaging/common/homelab-control-files-perms.socket" "$stage/usr/lib/systemd/system/homelab-control-files-perms.socket"
install -Dm0640 "$root/packaging/common/files-perms.enabled" "$stage/etc/homelab-control/files-perms.enabled"
install -Dm0644 "$root/packaging/common/homelab-control-storage-replace@.service" "$stage/usr/lib/systemd/system/homelab-control-storage-replace@.service"
install -Dm0644 "$root/packaging/common/homelab-control-storage-replace.socket" "$stage/usr/lib/systemd/system/homelab-control-storage-replace.socket"
install -Dm0640 "$root/packaging/common/storage-replace.enabled" "$stage/etc/homelab-control/storage-replace.enabled"
install -Dm0644 "$root/packaging/common/homelab-control-storage-apply@.service" "$stage/usr/lib/systemd/system/homelab-control-storage-apply@.service"
install -Dm0644 "$root/packaging/common/homelab-control-storage-apply.socket" "$stage/usr/lib/systemd/system/homelab-control-storage-apply.socket"
install -Dm0640 "$root/packaging/common/storage-apply.enabled" "$stage/etc/homelab-control/storage-apply.enabled"
install -Dm0644 "$root/packaging/common/homelab-control-docker-compose@.service" "$stage/usr/lib/systemd/system/homelab-control-docker-compose@.service"
install -Dm0644 "$root/packaging/common/homelab-control-docker-compose.socket" "$stage/usr/lib/systemd/system/homelab-control-docker-compose.socket"
install -Dm0640 "$root/packaging/common/docker-compose.enabled" "$stage/etc/homelab-control/docker-compose.enabled"
install -Dm0644 "$root/packaging/common/homelab-control-audit-retention.service" "$stage/usr/lib/systemd/system/homelab-control-audit-retention.service"
install -Dm0644 "$root/packaging/common/homelab-control-audit-retention.timer" "$stage/usr/lib/systemd/system/homelab-control-audit-retention.timer"
install -Dm0644 "$root/packaging/common/sysusers.conf" "$stage/usr/lib/sysusers.d/homelab-control.conf"
install -Dm0640 "$root/packaging/common/hc-api.env" "$stage/etc/homelab-control/hc-api.env"
install -Dm0640 "$root/packaging/common/audit-retention.conf" "$stage/etc/homelab-control/audit-retention.conf"
install -Dm0644 "$root/LICENSE.md" "$stage/usr/share/doc/homelab-control/LICENSE.md"
install -Dm0644 "$root/NOTICE.md"  "$stage/usr/share/doc/homelab-control/NOTICE.md"
install -Dm0644 "$root/docs/compliance/THIRD-PARTY-NOTICES.md" "$stage/usr/share/doc/homelab-control/THIRD-PARTY-NOTICES.md"
install -Dm0644 "$root/README.md"  "$stage/usr/share/doc/homelab-control/README.md"
# Debian Policy 12.5: machine-readable copyright file (generated, LA-12).
install -Dm0644 "$root/packaging/debian/copyright" "$stage/usr/share/doc/homelab-control/copyright"
mkdir -p "$stage/DEBIAN"
printf '%s\n' /etc/homelab-control/hc-api.env /etc/homelab-control/audit-retention.conf /etc/homelab-control/mergerfs-apply.enabled /etc/homelab-control/apt-apply.enabled /etc/homelab-control/storage-probe.enabled /etc/homelab-control/net-probe.enabled /etc/homelab-control/docker-probe.enabled /etc/homelab-control/storage-replace.enabled /etc/homelab-control/storage-apply.enabled /etc/homelab-control/docker-compose.enabled /etc/homelab-control/files-perms.enabled /etc/apparmor.d/usr.lib.homelab-control.hc-storage-probe /etc/apparmor.d/usr.lib.homelab-control.hc-mergerfs-apply /etc/apparmor.d/usr.lib.homelab-control.hc-apt-apply > "$stage/DEBIAN/conffiles"
cat > "$stage/DEBIAN/control" <<CTRL
Package: homelab-control
Provides: homelab-control-api
Conflicts: homelab-control-api
Replaces: homelab-control-api
Version: $ver
Architecture: $arch
Maintainer: Homelab Control developers <noreply@example.invalid>
Section: admin
Priority: optional
Depends: adduser | systemd, libpam-modules-bin
Recommends: systemd, smartmontools
Suggests: lvm2
Homepage: https://github.com/KRDucky/Homelab-Control
Description: Homelab Control API, web UI and privileged broker (development build, M1)
 Unprivileged API with authenticated sessions and a root broker that exposes
 only typed, read-only operations.
CTRL
cat > "$stage/DEBIAN/postinst" <<'POST'
#!/bin/sh
set -e
if [ "$1" = configure ]; then
  if command -v systemd-sysusers >/dev/null 2>&1; then
    systemd-sysusers /usr/lib/sysusers.d/homelab-control.conf
  elif ! getent passwd homelab-control >/dev/null; then
    adduser --system --group --no-create-home --home /nonexistent homelab-control
  fi
  chgrp homelab-control /etc/homelab-control /etc/homelab-control/hc-api.env /etc/homelab-control/audit-retention.conf
  # The marker is the off switch. An administrator who removed it must still be able to upgrade.
  if [ -e /etc/homelab-control/mergerfs-apply.enabled ]; then
    chgrp homelab-control /etc/homelab-control/mergerfs-apply.enabled
  fi
  if [ -e /etc/homelab-control/apt-apply.enabled ]; then
    chgrp homelab-control /etc/homelab-control/apt-apply.enabled
  fi
  if [ -e /etc/homelab-control/storage-probe.enabled ]; then
    chgrp homelab-control /etc/homelab-control/storage-probe.enabled
  fi
  if [ -e /etc/homelab-control/net-probe.enabled ]; then
    chgrp homelab-control /etc/homelab-control/net-probe.enabled
  fi
  if [ -e /etc/homelab-control/storage-replace.enabled ]; then
    chgrp homelab-control /etc/homelab-control/storage-replace.enabled
  fi
  if [ -e /etc/homelab-control/storage-apply.enabled ]; then
    chgrp homelab-control /etc/homelab-control/storage-apply.enabled
  fi
  if [ -e /etc/homelab-control/docker-probe.enabled ]; then
    chgrp homelab-control /etc/homelab-control/docker-probe.enabled
  fi
  if [ -e /etc/homelab-control/docker-compose.enabled ]; then
    chgrp homelab-control /etc/homelab-control/docker-compose.enabled
  fi
  if [ -e /etc/homelab-control/files-perms.enabled ]; then
    chgrp homelab-control /etc/homelab-control/files-perms.enabled
  fi
  chmod 0750 /etc/homelab-control
  install -d -m 0700 -o homelab-control -g homelab-control /var/log/homelab-control
  install -d -m 0700 -o homelab-control -g homelab-control /var/lib/homelab-control
  if [ -d /run/systemd/system ]; then systemctl daemon-reload || true; fi
  # Load (or reload after an upgrade) the helpers' AppArmor profiles now, as
  # dh_apparmor does; otherwise a changed profile applies only after a reboot,
  # and a helper whose unit requires its profile cannot start until then.
  if command -v aa-enabled >/dev/null 2>&1 && aa-enabled --quiet 2>/dev/null && command -v apparmor_parser >/dev/null 2>&1; then
    for p in hc-storage-probe hc-mergerfs-apply hc-apt-apply; do
      apparmor_parser -r -T -W "/etc/apparmor.d/usr.lib.homelab-control.$p" || true
    done
  fi
  # Audit retention runs daily from the first install on (it does nothing until
  # hc-api has created state.db). An upgrade keeps the administrator's choice.
  if [ -z "$2" ]; then
    systemctl enable homelab-control-audit-retention.timer >/dev/null 2>&1 || true
    if [ -d /run/systemd/system ]; then systemctl start homelab-control-audit-retention.timer || true; fi
  fi
  echo "homelab-control installed but NOT enabled. Sign in with an account on this"
  echo "host that is in the sudo group (uid 1000 or above, not root)."
  echo "Configure /etc/homelab-control/hc-api.env, then run:"
  echo "  systemctl enable --now homelab-control-broker.socket homelab-control.service"
  echo "The mergerfs apply marker is installed. Its socket is not enabled and does not start at boot."
  echo "APT settings and mirror changes need: systemctl enable --now homelab-control-apt-apply.socket"
fi
POST
cat > "$stage/DEBIAN/prerm" <<'PRE'
#!/bin/sh
set -e
if [ -d /run/systemd/system ] && [ "$1" = remove ]; then
  systemctl stop homelab-control.service homelab-control-broker.service homelab-control-broker.socket homelab-control-mergerfs-apply.socket 'homelab-control-mergerfs-apply@*' homelab-control-apt-apply.socket 'homelab-control-apt-apply@*' || true
  systemctl disable homelab-control.service homelab-control-broker.socket homelab-control-apt-apply.socket >/dev/null 2>&1 || true
  systemctl disable --now homelab-control-audit-retention.timer >/dev/null 2>&1 || true
fi
PRE
cat > "$stage/DEBIAN/postrm" <<'PRM'
#!/bin/sh
set -e
if [ "$1" = purge ]; then
  # users.json and oidc.json are from releases before ADR 0018 (no longer read).
  rm -f /etc/homelab-control/users.json /etc/homelab-control/oidc.json
  rmdir /etc/homelab-control 2>/dev/null || true
  echo "State, audit data and audit archives kept in /var/lib/homelab-control, /var/log/homelab-control and /var/log/homelab-control-broker (remove manually if no longer needed)."
fi
if [ -d /run/systemd/system ]; then systemctl daemon-reload || true; fi
PRM
chmod 0755 "$stage/DEBIAN/postinst" "$stage/DEBIAN/prerm" "$stage/DEBIAN/postrm"
mkdir -p "$root/build"
out="$root/build/homelab-control_${ver}_${arch}.deb"
find "$stage" -exec touch -h -d "@${SOURCE_DATE_EPOCH:-0}" {} +
dpkg-deb --root-owner-group -Zxz --build "$stage" "$out" >/dev/null
echo "$out"
