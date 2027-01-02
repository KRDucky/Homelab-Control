#!/usr/bin/env bash

# SPDX-FileCopyrightText: 2026 The Homelab Control Authors
#
# SPDX-License-Identifier: GPL-3.0-or-later

# M1 browser e2e against the real stack: package installed in a disposable
# Ubuntu systemd container (host network so the browser can reach loopback),
# broker socket-activated.
# Needs Docker access, python3 + playwright on the host. Disposable hosts only.
#
# Usage: tests/e2e/run-m1-e2e.sh <package.deb> [artifact-dir]
set -euo pipefail
pkg=${1:?package}; art=${2:-$(pwd)/tests/e2e/artifacts}
root=$(cd "$(dirname "$0")/../.." && pwd)
case ${REL:-stonking} in
  stonking) expected=ubuntu:26.10:stonking ;;
  resolute) expected=ubuntu:26.04:resolute ;;
  jammy) expected=ubuntu:22.04:jammy ;;
  *) echo "unsupported Ubuntu release" >&2; exit 2 ;;
esac
img=hc-${REL:-stonking}-systemd:m1
image_id=$(docker image inspect --format '{{.Id}}' "$img" 2>/dev/null) || { echo "build the image first: dev/disposable/systemd-container.sh ${REL:-stonking} <pkg>"; exit 1; }
if (exec 3<>"/dev/tcp/127.0.0.1/9180") 2>/dev/null; then echo "port 9180 busy on host"; exit 1; fi
echo "browser server rootfs image=$image_id"
name=hc-e2e-$$
trap 'docker rm -f "$name" >/dev/null 2>&1 || true' EXIT
docker run -d --name "$name" --privileged --network host --tmpfs /run --tmpfs /run/lock \
  --cgroupns=private "$image_id" /sbin/init >/dev/null
actual=$(docker exec "$name" sh -c '. /etc/os-release && echo "$ID:$VERSION_ID:$VERSION_CODENAME"')
[[ "$actual" == "$expected" ]] || { echo "wrong image: $actual" >&2; exit 2; }
for _ in $(seq 60); do
  state=$(docker exec "$name" systemctl is-system-running 2>/dev/null || true)
  [[ "$state" =~ ^(running|degraded)$ ]] && break
  sleep 0.5
done
if [[ ! "$state" =~ ^(running|degraded)$ ]]; then
  echo "systemd startup timeout: $state" >&2
  docker logs "$name" 2>&1 | tail -n 40 >&2 || true
  exit 1
fi
# Stage under /opt: systemd mounts a tmpfs over /tmp at boot on newer releases
# (e.g. 26.04), which hides files docker cp writes to the image layer.
docker exec "$name" mkdir -p /opt/hc
docker cp "$pkg" "$name":/opt/hc/pkg.deb
pw="e2e-$(head -c 9 /dev/urandom | od -An -tx1 | tr -d ' \n')"
docker exec -e PW="$pw" "$name" bash -euc '
  touch /etc/hc-disposable
  dpkg -i /opt/hc/pkg.deb >/dev/null
  # ADR 0018: a system account in the sudo group (no user-private group).
  id -u admin >/dev/null 2>&1 || useradd -m -N -g users -s /bin/bash admin
  usermod -aG sudo admin
  printf "admin:%s\n" "$PW" | chpasswd
  # Browser test over loopback without a TLS proxy: dev mode (loopback only).
  sed -i "s|^HC_API_ARGS=.*|HC_API_ARGS=-listen 127.0.0.1:9180 -dev-insecure-http|" /etc/homelab-control/hc-api.env
  systemctl enable --now homelab-control-broker.socket homelab-control.service >/dev/null 2>&1
'
for _ in $(seq 50); do curl -fsS http://127.0.0.1:9180/api/v1/health >/dev/null 2>&1 && break; sleep 0.2; done
mkdir -p "$art"; chmod 777 "$art"
HC_E2E_URL=http://127.0.0.1:9180 HC_E2E_PASSWORD="$pw" HC_E2E_ARTIFACTS="$art" \
HC_E2E_BROKER_STOP="docker exec $name systemctl stop homelab-control-broker.socket homelab-control-broker.service" \
  python3 "$root/tests/e2e/hc_m1_e2e.py"
