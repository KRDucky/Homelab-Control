#!/usr/bin/env bash

# SPDX-FileCopyrightText: 2026 The Homelab Control Authors
#
# SPDX-License-Identifier: GPL-3.0-or-later

# Regression tests for the disposable-host smoke harness:
#   1. smoke-user.sh is idempotent (a repeated run resets the existing system
#      account instead of failing on a duplicate) and changes no other account.
#   2. The password reaches chpasswd on stdin, never in argv.
# No root, no systemd, no network; stub account tools on PATH only.

set -u
here=$(CDPATH='' cd -- "$(dirname "$0")" && pwd)
n_pass=0
n_fail=0
check() {
  if [ "$2" = "$3" ]; then
    echo "PASS  $1"
    n_pass=$((n_pass + 1))
  else
    echo "FAIL  $1 (want [$2], got [$3])"
    n_fail=$((n_fail + 1))
  fi
}

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/bin" "$tmp/root/etc"
touch "$tmp/root/etc/hc-disposable"
printf 'keepme:x:1000:100::/home/keepme:/bin/bash\nadministrator:x:1001:100::/home/administrator:/bin/bash\n' >"$tmp/root/etc/passwd"
log="$tmp/calls.log"

# Stubs: log "tool args" (and chpasswd's stdin); useradd appends to passwd.
for tool in useradd usermod gpasswd chpasswd; do
  cat >"$tmp/bin/$tool" <<EOF
#!/usr/bin/env bash
echo "$tool \$*" >>"$log"
if [ "$tool" = chpasswd ]; then echo "stdin \$(cat)" >>"$log"; fi
if [ "$tool" = useradd ]; then echo "\${@: -1}:x:1002:100::/home/\${@: -1}:/bin/bash" >>"$tmp/root/etc/passwd"; fi
EOF
  chmod +x "$tmp/bin/$tool"
done

run_smoke_user() {
  PATH="$tmp/bin:$PATH" HC_SMOKE_ROOT="$tmp/root" HC_SMOKE_USER=admin HC_SMOKE_PW="pw-12345678" "$here/smoke-user.sh"
}

rc=0; run_smoke_user || rc=$?
check "first run exits 0" 0 "$rc"
check "first run creates the account" 1 "$(grep -c '^useradd .*-m -N -g users -s /bin/bash admin$' "$log" || true)"
check "first run adds sudo" 1 "$(grep -c '^usermod .*-aG sudo admin$' "$log" || true)"
check "admin created exactly once" 1 "$(grep -c '^admin:' "$tmp/root/etc/passwd" || true)"
check "keepme preserved" 1 "$(grep -c '^keepme:' "$tmp/root/etc/passwd" || true)"
check "administrator preserved" 1 "$(grep -c '^administrator:' "$tmp/root/etc/passwd" || true)"
check "password on stdin" 1 "$(grep -c '^stdin admin:pw-12345678$' "$log" || true)"
check "password never in argv" 0 "$(grep -v '^stdin ' "$log" | grep -c 'pw-12345678' || true)"

: >"$log"
rc=0; run_smoke_user || rc=$?
check "repeated run exits 0" 0 "$rc"
check "repeated run does not create again" 0 "$(grep -c '^useradd' "$log" || true)"
check "repeated run resets the shell" 1 "$(grep -c '^usermod .*-s /bin/bash admin$' "$log" || true)"
check "repeated run resets the password" 1 "$(grep -c '^chpasswd' "$log" || true)"
check "admin still unique" 1 "$(grep -c '^admin:' "$tmp/root/etc/passwd" || true)"

rm "$tmp/root/etc/hc-disposable"
rc=0; run_smoke_user >/dev/null 2>&1 || rc=$?
check "refuses without the disposable marker" 1 "$rc"

echo "test_smoke_repeatability: $n_pass passed, $n_fail failed"
[ "$n_fail" -eq 0 ]
