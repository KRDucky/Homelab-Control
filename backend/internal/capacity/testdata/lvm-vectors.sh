#!/bin/bash
# SPDX-FileCopyrightText: 2026 The Homelab Control Authors
#
# SPDX-License-Identifier: GPL-3.0-or-later
# Ground truth for internal/capacity CalculateLVM (C-1): for each layout, the
# largest LV (in logical extents) that lvcreate accepts with --alloc normal, on
# loop devices inside this disposable VM. Output: one JSON object per line.
set -u
W=/root/lvmvec; mkdir -p $W; cd $W
PE=4
run_case() { # name type "lvcreate args" sizes-in-MiB...
  local name=$1 type=$2 args=$3; shift 3
  local devs=() i=0
  for s in "$@"; do
    truncate -s ${s}M pv$i.img; devs+=("$(losetup --find --show pv$i.img)"); i=$((i+1))
  done
  pvcreate -q -y "${devs[@]}" >/dev/null
  vgcreate -q -s ${PE}M vgvec "${devs[@]}" >/dev/null
  local free=() total=0
  for d in "${devs[@]}"; do
    f=$(pvs --noheadings -o pv_pe_count "$d" | tr -d ' '); free+=("$f"); total=$((total+f))
  done
  local lo=0 hi=$total
  while [ $lo -lt $hi ]; do # largest L that lvcreate --test accepts
    mid=$(( (lo+hi+1)/2 ))
    if lvcreate --test -q -y --type $type $args -l $mid -n t vgvec >/dev/null 2>&1; then lo=$mid; else hi=$((mid-1)); fi
  done
  local real=0 alloc=0
  if [ $lo -gt 0 ] && lvcreate -q -y -an -Zn --type $type $args -l $lo -n t vgvec >/dev/null 2>&1; then
    real=$(lvs --noheadings -o lv_size --units b --nosuffix vgvec/t | tr -d ' '); real=$((real/(PE*1048576)))
    alloc=$(vgs --noheadings -o vg_extent_count,vg_free_count vgvec | awk '{print $1-$2}')
  fi
  printf '{"case":"%s","type":"%s","args":"%s","pe_mib":%d,"pv_pe":[%s],"max_le":%d,"real_le":%d,"allocated_pe":%d}\n' \
    "$name" "$type" "$args" $PE "$(IFS=,; echo "${free[*]}")" $lo $real $alloc
  vgremove -q -y -f vgvec >/dev/null 2>&1; pvremove -q -y "${devs[@]}" >/dev/null 2>&1
  for d in "${devs[@]}"; do losetup -d "$d"; done; rm -f pv*.img
}
lvm version | head -1 >&2
run_case raid1-2x1G      raid1   "-m 1"       1024 1024
run_case raid5-3x1G      raid5   "-i 2"       1024 1024 1024
run_case raid5-mixed4    raid5   "-i 2"       512 1024 1024 2048
run_case raid6-5x1G      raid6   "-i 3"       1024 1024 1024 1024 1024
run_case raid6-mixed6    raid6   "-i 3"       1024 1024 1024 2048 2048 512
run_case raid10-4x1G     raid10  "-i 2 -m 1"  1024 1024 1024 1024
run_case raid0-3x1G      raid0   "-i 3"       1024 1024 1024
run_case striped-3mixed  striped "-i 3"       512 1024 2048
run_case raid6-7x2G      raid6   "-i 5"       2048 2048 2048 2048 2048 2048 2048
