#!/usr/bin/env bash

# SPDX-FileCopyrightText: 2026 The Homelab Control Authors
#
# SPDX-License-Identifier: GPL-3.0-or-later

# One-command M1 validation in a disposable libvirt VM (host side).
#   dev/vm/run-m1-validation.sh <vm-name> <release> <package.deb>
#   e.g. dev/vm/run-m1-validation.sh hc-test-u2610 26.10 build/homelab-control_*.deb
# Creates the VM if it does not exist (hc-vm.sh enforces the hc-test-/pool/network limits),
# stages the package and tests, runs dev/vm/guest-validate.sh as root inside the guest,
# and copies results to docs/evidence/m1/vm-<release>-<UTC>/. The VM is left running for
# inspection; remove it with: dev/vm/hc-vm.sh destroy <vm-name> --yes
set -euo pipefail
name=${1:?vm name (hc-test-...)}; rel=${2:?release}; pkg=${3:?package.deb}
root=$(cd "$(dirname "$0")/../.." && pwd); vm="$root/dev/vm/hc-vm.sh"
cn=$("$vm" codename "$rel")
[ -f "$pkg" ] || { echo "no package $pkg"; exit 1; }
axe="$root/frontend/app/node_modules/axe-core/axe.min.js"
[ -f "$axe" ] || { echo "missing $axe — run 'make deps' (npm ci --ignore-scripts) first"; exit 1; }
out="$root/docs/evidence/m1/vm-$rel-$(date -u +%Y%m%dT%H%M%SZ)"; tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT

"$vm" preflight
if virsh --connect qemu:///system dominfo "$name" >/dev/null 2>&1; then
  desc=$(virsh --connect qemu:///system desc "$name")
  [[ "$desc" == *"Homelab Control disposable test VM ($rel). created-by=homelab-control/dev/vm/hc-vm.sh"* ]] ||
    { echo "wrong harness or release. Guest retained. Inspect with dev/vm/hc-vm.sh diagnose $name" >&2; exit 2; }
  "$vm" verify-disk "$name" "$rel"
  "$vm" wait "$name"
else "$vm" create "$name" "$rel"; fi

# A retained VM may predate the requested release. Refuse before staging.
actual=$("$vm" ssh "$name" '. /etc/os-release && echo "$ID:$VERSION_ID:$VERSION_CODENAME"')
[[ "$actual" == "ubuntu:$rel:$cn" ]] || { echo "wrong guest: $actual" >&2; exit 2; }

"$vm" ssh "$name" 'test -e /etc/hc-disposable && systemd-detect-virt --vm --quiet'
# Stage inputs (no git checkout or toolchain needed in the guest).
mkdir -p "$tmp/hc/tests"
cp "$pkg" "$tmp/hc/pkg.deb"; cp "$axe" "$tmp/hc/axe.min.js"
cp -r "$root/tests/systemd" "$root/tests/e2e" "$tmp/hc/tests/"
rm -rf "$tmp/hc/tests/e2e/artifacts"
cp "$root/dev/vm/guest-validate.sh" "$tmp/hc/"
"$vm" verify-disk "$name" "$rel" >"$tmp/disk-evidence"
"$vm" ssh "$name" 'sudo rm -rf /opt/hc && sudo install -d /opt/hc'
tar -C "$tmp/hc" -cf - . | "$vm" ssh "$name" 'sudo tar -C /opt/hc --no-same-owner -xf - && sudo chown -R root:root /opt/hc'

# Only host-generated diagnostics survive an incomplete collection. Never publish a partial tree.
umask 077
stage=
phase=console
rc=0
finish() {
  local status=$? failure
  trap - EXIT
  set +e
  if [[ "$phase" != complete ]]; then
    if ((rc)); then status=$rc; elif ((status == 0)); then status=1; fi
    if failure=$(mktemp -d -t hc-vm-failure.XXXXXXXX); then
      {
        printf 'INCOMPLETE phase=%s guest_exit=%s exit=%s release=%s\n' "$phase" "$rc" "$status" "$rel"
        date -u +%FT%TZ
        cat "$tmp/disk-evidence"
        if [[ -f "$tmp/guest-console.log" ]]; then
          echo "console_bytes=$(wc -c <"$tmp/guest-console.log")"
          echo "console_sha256=$(sha256sum <"$tmp/guest-console.log" | cut -d" " -f1)"
        fi
      } >"$failure/status.txt"
      echo "Incomplete validation. Private diagnostics: $failure/status.txt" >&2
    else
      echo "Cannot save diagnostics. Phase=$phase guest_exit=$rc" >&2
    fi
  fi
  if [[ -n "$stage" ]]; then rm -rf -- "$stage"; fi
  rm -rf -- "$tmp"
  exit "$status"
}
trap finish EXIT
set +e
"$vm" ssh "$name" 'sudo bash /opt/hc/guest-validate.sh' 2>&1 |
  python3 -I "$root/dev/vm/collect_evidence.py" console "$tmp/guest-console.log"
codes=("${PIPESTATUS[@]}")
rc=${codes[0]}
set -e
(( codes[1] == 0 )) || exit "${codes[1]}"

phase=transfer
"$vm" ssh "$name" 'sudo tar -C /opt/hc -cf - out' |
  python3 -I "$root/dev/vm/collect_evidence.py" archive "$tmp/guest.tar"
phase=extract
mkdir -p "$(dirname "$out")"
stage=$(mktemp -d "$(dirname "$out")/.collect.XXXXXXXX")
python3 -I "$root/dev/vm/collect_evidence.py" extract "$tmp/guest.tar" "$stage/out"
phase=metadata
cp "$tmp/guest-console.log" "$stage/out/guest-console.log"
{
  echo "host_kernel=$(uname -r)"
  echo "host_os=$(. /etc/os-release && echo "$PRETTY_NAME")"
  echo "host_cpu=$(grep -m1 'model name' /proc/cpuinfo | cut -d: -f2- | sed 's/^ //')"
  echo "libvirt=$(virsh --connect qemu:///system version 2>/dev/null | tr '\n' ' ')"
  echo "qemu=$(qemu-system-x86_64 --version 2>/dev/null | head -1)"
  echo "virt_install=$(virt-install --version 2>/dev/null)"
  echo "vm_name=$name release=$rel"
  cat "$tmp/disk-evidence"
  echo "== domain"; virsh --connect qemu:///system dumpxml "$name" | grep -E '<(name|memory|vcpu|source |model |type )' | sed 's/^ *//'
} > "$stage/out/host-environment.txt"
echo "guest_validate_exit=$rc" >> "$stage/out/host-environment.txt"
phase=publish
mv -Tn "$stage/out" "$out"
[[ ! -e "$stage/out" ]] || { echo "evidence destination exists" >&2; exit 1; }
phase=complete
echo "evidence: $out (guest exit $rc)"
exit "$rc"
