#!/bin/bash
# SPDX-FileCopyrightText: 2026 The Homelab Control Authors
#
# SPDX-License-Identifier: GPL-3.0-or-later
# Ground truth for internal/capacity CalculateLVM (C-1): for each layout, the
# largest LV (in logical extents) that lvcreate accepts with --alloc normal, on
# loop devices inside a disposable VM. Run as root in that VM only. Output: one
# JSON object per line on stdout.
#
# It removes only what this run created and checked: a uniquely named volume
# group whose physical volumes are exactly this run's loop devices, the loop
# devices it attached and the images in its own private directory. Any setup,
# measurement or cleanup failure stops the run with a non-zero exit; whatever
# could not be removed is left in place and named on stderr.
# tests/vm-fixtures/lvm-vectors-test.sh runs it against stub commands.
set -euo pipefail
umask 077
PE=4
W=$(mktemp -d "${LVMVEC_TMPDIR:-/var/tmp}/hc-lvmvec.XXXXXXXX")
VG=hcvec_$(od -An -N6 -tx1 /dev/urandom | tr -d ' \n')
LOOPS=() IMAGES=() VG_MADE=0 PVS_MADE=0

die() {
  echo "lvm-vectors: $*" >&2
  exit 1
}

# cleanup undoes this run's own work, newest first. It never touches a volume
# group it did not create, or one whose PVs are not exactly its loop devices.
cleanup() {
  local ok=1 d
  if [ "$VG_MADE" = 1 ]; then
    local have want
    have=$(vgs --noheadings -o pv_name "$VG" 2>/dev/null | tr -d ' ' | sort) || have=
    want=$(printf '%s\n' "${LOOPS[@]}" | sort)
    if [ "$have" = "$want" ] && vgremove -q -y -f "$VG" >/dev/null; then
      VG_MADE=0
    else
      echo "lvm-vectors: left volume group $VG in place (its PVs are not this run's, or vgremove failed)" >&2
      ok=0
    fi
  fi
  if [ "$PVS_MADE" = 1 ] && [ "$VG_MADE" = 0 ]; then
    if pvremove -q -y "${LOOPS[@]}" >/dev/null; then
      PVS_MADE=0
    else
      echo "lvm-vectors: pvremove failed on ${LOOPS[*]}" >&2
      ok=0
    fi
  fi
  local left=()
  if [ "$VG_MADE" = 0 ] && [ "$PVS_MADE" = 0 ]; then
    for d in "${LOOPS[@]}"; do
      if ! losetup -d "$d"; then
        echo "lvm-vectors: could not detach $d" >&2
        left+=("$d")
        ok=0
      fi
    done
  else
    left=("${LOOPS[@]}")
  fi
  LOOPS=("${left[@]}")
  if [ ${#LOOPS[@]} -eq 0 ]; then
    rm -f -- "${IMAGES[@]}"
    IMAGES=()
  else
    echo "lvm-vectors: kept ${IMAGES[*]} (loop devices still attached)" >&2
  fi
  [ $ok = 1 ]
}
trap 'cleanup || true; [ ${#IMAGES[@]} -gt 0 ] || rmdir -- "$W" 2>/dev/null || true' EXIT

# fits reports whether lvcreate --test accepts an LV of $1 extents. Any answer
# other than success or "not enough extents" stops the run, so an operational
# error is never read as a capacity limit.
fits() {
  local out
  if out=$(lvcreate --test -q -y --alloc normal --type "$TYPE" "${ARGS[@]}" -l "$1" -n t "$VG" 2>&1); then
    return 0
  fi
  case $out in
    *"Insufficient suitable allocatable extents"* | *"Insufficient free space"* | *"insufficient free space"*) return 1 ;;
  esac
  die "lvcreate --test -l $1 failed for another reason: $out"
}

run_case() { # name type "lvcreate args" sizes-in-MiB...
  local name=$1 argstr=$3 i=0 s img d
  TYPE=$2
  read -r -a ARGS <<<"$argstr"
  shift 3
  for s in "$@"; do
    img=$W/pv$i.img
    [ ! -e "$img" ] || die "$img already exists"
    truncate -s "${s}M" "$img"
    IMAGES+=("$img")
    d=$(losetup --find --show "$img")
    LOOPS+=("$d")
    i=$((i + 1))
  done
  ! vgs "$VG" >/dev/null 2>&1 || die "volume group $VG already exists"
  pvcreate -q -y "${LOOPS[@]}" >/dev/null
  PVS_MADE=1
  vgcreate -q -s "${PE}M" "$VG" "${LOOPS[@]}" >/dev/null
  VG_MADE=1
  local free=() total=0 f
  for d in "${LOOPS[@]}"; do
    f=$(pvs --noheadings -o pv_pe_count "$d" | tr -d ' ')
    [[ $f =~ ^[0-9]+$ ]] || die "pvs gave no extent count for $d: $f"
    free+=("$f")
    total=$((total + f))
  done
  local lo=0 hi=$total mid
  while [ $lo -lt $hi ]; do # largest L that lvcreate --test accepts
    mid=$(((lo + hi + 1) / 2))
    if fits $mid; then lo=$mid; else hi=$((mid - 1)); fi
  done
  [ $lo -gt 0 ] || die "$name: no LV size fits"
  lvcreate -q -y -an -Zn --alloc normal --type "$TYPE" "${ARGS[@]}" -l $lo -n t "$VG" >/dev/null
  local real alloc
  real=$(lvs --noheadings -o lv_size --units b --nosuffix "$VG/t" | tr -d ' ')
  [[ $real =~ ^[0-9]+$ ]] || die "$name: lvs gave no size: $real"
  real=$((real / (PE * 1048576)))
  alloc=$(vgs --noheadings -o vg_extent_count,vg_free_count "$VG" |
    awk 'NF == 2 && $1 ~ /^[0-9]+$/ && $2 ~ /^[0-9]+$/ {print $1 - $2}')
  [[ $alloc =~ ^[0-9]+$ ]] || die "$name: vgs gave no extent counts"
  printf '{"case":"%s","type":"%s","args":"%s","pe_mib":%d,"pv_pe":[%s],"max_le":%d,"real_le":%d,"allocated_pe":%d}\n' \
    "$name" "$TYPE" "$argstr" $PE "$(
      IFS=,
      echo "${free[*]}"
    )" $lo "$real" "$alloc"
  cleanup || die "cleanup after $name failed"
}

lvm version | head -1 >&2
run_case raid1-2x1G raid1 "-m 1" 1024 1024
run_case raid5-3x1G raid5 "-i 2" 1024 1024 1024
run_case raid5-mixed4 raid5 "-i 2" 512 1024 1024 2048
run_case raid6-5x1G raid6 "-i 3" 1024 1024 1024 1024 1024
run_case raid6-mixed6 raid6 "-i 3" 1024 1024 1024 2048 2048 512
run_case raid10-4x1G raid10 "-i 2 -m 1" 1024 1024 1024 1024
run_case raid0-3x1G raid0 "-i 3" 1024 1024 1024
run_case striped-3mixed striped "-i 3" 512 1024 2048
run_case raid6-7x2G raid6 "-i 5" 2048 2048 2048 2048 2048 2048 2048
