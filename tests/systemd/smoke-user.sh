#!/usr/bin/env bash

# SPDX-FileCopyrightText: 2026 The Homelab Control Authors
#
# SPDX-License-Identifier: GPL-3.0-or-later

# Idempotent test-account setup on a disposable host. Since ADR 0018 Homelab
# Control signs people in with system accounts: uid 1000 or above, a login
# shell and an explicit membership of the sudo group. This creates such an
# account (or, on a repeated run, resets the existing one's shell, sudo
# membership and password). The account gets no user-private group, so it
# never collides with an existing group of the same name. No other account is
# changed. Test-only; callers gate on /etc/hc-disposable.
#
# Env:
#   HC_SMOKE_USER    account name (default admin)
#   HC_SMOKE_PW      password to set (required)
#   HC_SMOKE_ADMIN   1 (default): member of sudo; 0: an ordinary account
#   HC_SMOKE_ROOT    root of the account files (default /; tests use a copy)
set -euo pipefail

r=${HC_SMOKE_ROOT:-/}
[ -e "$r/etc/hc-disposable" ] || { echo "refusing: touch /etc/hc-disposable to confirm a disposable host" >&2; exit 1; }
user=${HC_SMOKE_USER:-admin}
pw=${HC_SMOKE_PW:?HC_SMOKE_PW is required}
admin=${HC_SMOKE_ADMIN:-1}
root_opt=()
[ "$r" = / ] || root_opt=(--root "$r")

if grep -q "^$user:" "$r/etc/passwd"; then
  usermod "${root_opt[@]}" -s /bin/bash "$user"
else
  useradd "${root_opt[@]}" -m -N -g users -s /bin/bash "$user"
fi
if [ "$admin" = 1 ]; then
  usermod "${root_opt[@]}" -aG sudo "$user"
else
  gpasswd "${root_opt[@]}" -d "$user" sudo >/dev/null 2>&1 || true
fi
# chpasswd reads "name:password" on stdin, so the password is never in argv.
printf '%s:%s\n' "$user" "$pw" | chpasswd "${root_opt[@]}"
