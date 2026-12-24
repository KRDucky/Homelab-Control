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
# group whose physical volumes are exactly this run's loop devices, loop
# devices still attached to the images it attached them to (inode and path,
# checked right before each step that writes), and the images in its own
# private directory once their loop devices are confirmed gone. Each cleanup
# step runs once. Any setup, measurement or cleanup failure stops the run with
# a non-zero exit; whatever was not removed is left in place and named.
# tests/vm-fixtures/lvm-vectors-test.sh runs it against stub commands.
set -euo pipefail
umask 077
PE=4
PE_BYTES=$((PE * 1048576))
W=$(mktemp -d "${LVMVEC_TMPDIR:-/var/tmp}/hc-lvmvec.XXXXXXXX")
VG=hcvec_$(od -An -N6 -tx1 /dev/urandom | tr -d ' \n')
# LOOPS and IMAGES are this case's; BACK[loop] is the "inode path" of the image
# it was attached to. KEPT names what a failed step left behind: it is never
# touched again, by this run or its exit trap.
LOOPS=() IMAGES=() KEPT=() VG_MADE=0 PVS_MADE=0 CLEANED=1
declare -A BACK=()

die() {
  echo "lvm-vectors: $*" >&2
  exit 1
}

# backing prints "inode path" of the file loop device $1 is attached to, or
# nothing when it is not attached.
backing() {
  losetup -n --raw -O BACK-INO,BACK-FILE -l "$1" 2>/dev/null | head -1 || true
}

# owned checks that each named loop device is still attached to the image
# this run attached it to (same inode and path), right before a step that
# writes to it. Another process may have detached and reused the name.
owned() {
  local d
  for d in "$@"; do
    [ "$(backing "$d")" = "${BACK[$d]:-}" ] || {
      echo "lvm-vectors: $d is no longer attached to ${BACK[$d]#* } (now: $(backing "$d")); not touching it" >&2
      return 1
    }
  done
}

# gone waits up to 5 s for loop device $1 to drop this run's image. A detach
# can be deferred while the device is open, so a zero exit proves nothing.
gone() {
  local i
  for i in $(seq 50); do
    [ "$(backing "$1")" = "${BACK[$1]}" ] || return 0
    sleep 0.1
  done
  return 1
}

# cleanup undoes this case's own work, newest first, once: a step that fails
# leaves its resource and everything under it in place, named on stderr, and
# nothing is retried. It never touches a volume group it did not create, one
# whose PVs are not exactly this case's loop devices, or a loop device that is
# no longer attached to this case's image.
cleanup() {
  CLEANED=1
  local ok=1 d have want
  if [ "$VG_MADE" = 1 ]; then
    have=$(vgs --noheadings -o pv_name "$VG" 2>/dev/null | tr -d ' ' | sort) || have=
    want=$(printf '%s\n' "${LOOPS[@]}" | sort)
    if [ "$have" = "$want" ] && owned "${LOOPS[@]}" && vgremove -q -y -f "$VG" >/dev/null; then
      VG_MADE=0
    else
      echo "lvm-vectors: left volume group $VG in place (its PVs are not this run's, or vgremove failed)" >&2
      ok=0
    fi
  fi
  if [ "$VG_MADE" = 0 ] && [ "$PVS_MADE" = 1 ]; then
    if owned "${LOOPS[@]}" && pvremove -q -y "${LOOPS[@]}" >/dev/null; then
      PVS_MADE=0
    else
      echo "lvm-vectors: pvremove failed or was refused on ${LOOPS[*]}" >&2
      ok=0
    fi
  fi
  local left=() keep=()
  if [ "$VG_MADE" = 0 ] && [ "$PVS_MADE" = 0 ]; then
    for d in "${LOOPS[@]}"; do
      if owned "$d" && losetup -d "$d" && gone "$d"; then
        continue
      fi
      echo "lvm-vectors: could not confirm $d detached from ${BACK[$d]#* }" >&2
      left+=("$d")
      keep+=("${BACK[$d]#* }")
      ok=0
    done
  else
    left=("${LOOPS[@]}")
    keep=("${IMAGES[@]}")
  fi
  local img
  for img in "${IMAGES[@]}"; do
    if printf '%s\n' "${keep[@]}" | grep -qxF -- "$img"; then
      continue
    fi
    if ! rm -f -- "$img"; then
      echo "lvm-vectors: could not remove $img" >&2
      keep+=("$img")
      ok=0
    fi
  done
  [ ${#left[@]} -eq 0 ] || KEPT+=("loop devices: ${left[*]}")
  [ ${#keep[@]} -eq 0 ] || KEPT+=("images: ${keep[*]}")
  [ "$VG_MADE" = 0 ] || KEPT+=("volume group: $VG")
  [ "$PVS_MADE" = 0 ] || [ "$VG_MADE" = 1 ] || KEPT+=("physical volumes: ${LOOPS[*]}")
  LOOPS=() IMAGES=() VG_MADE=0 PVS_MADE=0 BACK=()
  [ $ok = 1 ]
}

on_exit() {
  local rc=$?
  # Only a case stopped before its own cleanup is cleaned up here; a cleanup
  # that already ran, and failed, is not repeated.
  [ "$CLEANED" = 1 ] || cleanup || rc=1
  if [ ${#KEPT[@]} -gt 0 ]; then
    echo "lvm-vectors: left in place in $W, remove by hand after checking:" >&2
    printf '  %s\n' "${KEPT[@]}" >&2
    rc=1
  elif ! rmdir -- "$W"; then
    echo "lvm-vectors: could not remove $W" >&2
    rc=1
  fi
  exit $rc
}
trap on_exit EXIT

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

# stripes is the number of data stripes of the case's arguments (-i), 1 if none.
stripes() {
  local prev= a n=1
  for a in "${ARGS[@]}"; do
    [ "$prev" != -i ] || n=$a
    prev=$a
  done
  echo "$n"
}

run_case() { # name type "lvcreate args" sizes-in-MiB...
  local name=$1 argstr=$3 i=0 s img d
  CLEANED=0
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
    BACK[$d]="$(stat -c %i -- "$img") $img"
    i=$((i + 1))
  done
  ! vgs "$VG" >/dev/null 2>&1 || die "volume group $VG already exists"
  owned "${LOOPS[@]}" || die "$name: a loop device changed hands before pvcreate"
  PVS_MADE=1 # set before the command: a pvcreate that fails half-way may have written some
  pvcreate -q -y "${LOOPS[@]}" >/dev/null
  owned "${LOOPS[@]}" || die "$name: a loop device changed hands before vgcreate"
  vgcreate -q -s "${PE}M" "$VG" "${LOOPS[@]}" >/dev/null || {
    # A failed vgcreate made no group; the PVs are this case's to remove.
    die "$name: vgcreate failed"
  }
  VG_MADE=1
  local free=() total=0 f
  for d in "${LOOPS[@]}"; do
    f=$(pvs --noheadings -o pv_pe_count "$d" | tr -d ' ')
    [[ $f =~ ^[1-9][0-9]*$ ]] || die "pvs gave no extent count for $d: $f"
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
  # The measurement must be possible before it is written down: a positive,
  # extent-aligned size of at least the requested extents (lvcreate rounds up
  # to a whole stripe, never by a stripe or more), inside the group's extents.
  local bytes real counts vg_pe vg_free alloc st
  bytes=$(lvs --noheadings -o lv_size --units b --nosuffix "$VG/t" | tr -d ' ')
  [[ $bytes =~ ^[1-9][0-9]*$ ]] || die "$name: lvs gave no positive size: $bytes"
  [ $((bytes % PE_BYTES)) -eq 0 ] || die "$name: LV size $bytes is not a whole number of extents"
  real=$((bytes / PE_BYTES))
  st=$(stripes)
  [ "$real" -ge "$lo" ] && [ "$real" -lt $((lo + st)) ] ||
    die "$name: LV has $real extents for the $lo requested (data stripes $st)"
  counts=$(vgs --noheadings -o vg_extent_count,vg_free_count "$VG")
  read -r vg_pe vg_free <<<"$counts"
  [[ $vg_pe =~ ^[0-9]+$ && $vg_free =~ ^[0-9]+$ ]] || die "$name: vgs gave no extent counts: $counts"
  [ "$vg_pe" -eq "$total" ] || die "$name: the group has $vg_pe extents, its PVs $total"
  alloc=$((vg_pe - vg_free))
  [ "$vg_free" -le "$vg_pe" ] && [ "$alloc" -ge "$real" ] ||
    die "$name: $alloc extents allocated for an LV of $real (group $vg_pe, free $vg_free)"
  printf '{"case":"%s","type":"%s","args":"%s","pe_mib":%d,"pv_pe":[%s],"max_le":%d,"real_le":%d,"allocated_pe":%d}\n' \
    "$name" "$TYPE" "$argstr" $PE "$(
      IFS=,
      echo "${free[*]}"
    )" $lo "$real" "$alloc"
  cleanup || die "cleanup after $name failed; nothing was retried"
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
