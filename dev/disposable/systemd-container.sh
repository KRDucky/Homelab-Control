#!/usr/bin/env bash

# SPDX-FileCopyrightText: 2026 The Homelab Control Authors
#
# SPDX-License-Identifier: GPL-3.0-or-later

# Boots a disposable Ubuntu container with systemd as PID 1 and runs the
# package smoke test inside it. Needs root, docker and debootstrap, and network
# access to archive.ubuntu.com. Used when no hypervisor is available; a VM
# (dev/vm) or a CI runner is preferred when you have one.
#
# Usage: dev/disposable/systemd-container.sh <stonking|resolute|jammy> <package.deb> [extra smoke env...]
set -euo pipefail
rel=${1:?release (stonking|resolute|jammy)}; pkg=${2:?package}; shift 2
[[ "$rel" =~ ^(stonking|resolute|jammy)$ ]] || { echo "unsupported release $rel"; exit 2; }
# Older debootstrap packages predate 26.04; every Ubuntu
# release since 7.10 uses the same bootstrap script, so fall back to it.
dbs_script=()
[ -e "/usr/share/debootstrap/scripts/$rel" ] || dbs_script=(/usr/share/debootstrap/scripts/gutsy)
# Ubuntu 26.10 dropped the classic dbus package; dbus-broker provides the system bus there.
bus=dbus; [ "$rel" = stonking ] && bus=dbus-broker
root=$(cd "$(dirname "$0")/../.." && pwd)
rootfs=/srv/hc-rootfs/$rel
img=hc-$rel-systemd:m1
if ! docker image inspect "$img" >/dev/null 2>&1; then
  if [ ! -f "$rootfs/.done" ]; then
    rm -rf "$rootfs"; mkdir -p "$rootfs"
    debootstrap --variant=minbase \
      --include=systemd,systemd-sysv,$bus,adduser,curl,ca-certificates,perl,python3,procps,iproute2,pciutils,usbutils,kmod,udev,openssh-server \
      "$rel" "$rootfs" http://archive.ubuntu.com/ubuntu "${dbs_script[@]}"
    touch "$rootfs/.done"
  fi
  tar -C "$rootfs" -c . | docker import - "$img" >/dev/null
fi
# Record the image actually selected, including cached imports.
image_id=$(docker image inspect --format '{{.Id}}' "$img")
echo "systemd rootfs $rel image=$image_id"
name=hc-sd-$rel-$$
vol=$(mktemp -d /srv/hc-vol.XXXXXX)   # real local filesystem (host ext4/xfs) bound in as /srv/data
trap 'docker rm -f "$name" >/dev/null 2>&1 || true; rm -rf "$vol"' EXIT
# Give systemd a private tree. Never mount the host cgroup hierarchy.
docker run -d --name "$name" --privileged -e container=docker --tmpfs /run --tmpfs /run/lock \
  --cgroupns=private -v "$vol":/srv/data "$image_id" /sbin/init >/dev/null
state=""
for _ in $(seq 60); do
  state=$(docker exec "$name" systemctl is-system-running 2>/dev/null || true)
  [[ "$state" =~ ^(running|degraded)$ ]] && break; sleep 0.5
done
echo "container $name: systemd state=$state"
if [[ ! "$state" =~ ^(running|degraded)$ ]]; then
  echo "ERROR: systemd did not reach running/degraded in the container; init output:"
  docker logs "$name" 2>&1 | tail -n 40 || true
  exit 1
fi
docker exec "$name" systemctl list-units --failed --no-legend --no-pager || true
actual=$(docker exec "$name" sh -c '. /etc/os-release && echo "$ID:$VERSION_ID:$VERSION_CODENAME"')
case "$rel" in
  stonking) version=26.10 ;;
  resolute) version=26.04 ;;
  jammy) version=22.04 ;;
esac
[[ "$actual" == "ubuntu:$version:$rel" ]] || { echo "wrong image: $actual" >&2; exit 2; }
docker exec "$name" touch /etc/hc-disposable
# Stage under /opt: systemd mounts a tmpfs over /tmp at boot on newer releases
# (e.g. 26.04), which hides files docker cp writes to the image layer.
docker exec "$name" mkdir -p /opt/hc
docker cp "$pkg" "$name":/opt/hc/pkg.deb
docker cp "$root/tests/systemd" "$name":/opt/hc/tests
# The upgrade test must start from a clean instance, before smoke installs the new deb.
if [[ ${1:-} == --upgrade ]]; then
  [[ $# == 2 && -f $2 ]] || { echo "expected --upgrade old.deb" >&2; exit 2; }
  docker cp "$2" "$name":/opt/hc/old.deb
  docker exec "$name" mkdir -p /opt/hc/tests/packaging /opt/hc/tests/systemd
  docker cp "$root/tests/packaging/upgrade-test.sh" "$name":/opt/hc/tests/packaging/
  docker cp "$root/tests/systemd/smoke-user.sh" "$name":/opt/hc/tests/systemd/
  docker exec "$name" apt-get update --error-on=any
  docker exec "$name" /opt/hc/tests/packaging/upgrade-test.sh /opt/hc/old.deb /opt/hc/pkg.deb
  exit 0
fi
env_args=()
for kv in "$@"; do env_args+=(-e "$kv"); done
docker exec "${env_args[@]}" "$name" /opt/hc/tests/systemd-smoke.sh /opt/hc/pkg.deb
