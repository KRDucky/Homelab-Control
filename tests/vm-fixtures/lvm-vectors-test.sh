#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 The Homelab Control Authors
# SPDX-License-Identifier: GPL-3.0-or-later
#
# Runs backend/internal/capacity/testdata/lvm-vectors.sh against stub LVM,
# losetup and rm commands (no root, no devices). The stubs keep real state: which
# loop device is attached to which file, which devices are PVs, and which group
# holds them. The checks: it removes only the group it created, after its PVs;
# never reads an operational lvcreate error as a capacity limit; passes --alloc
# normal; runs each cleanup step once; never writes to a loop device that changed
# hands; keeps images whose loop devices are not confirmed gone; and refuses
# impossible measurements.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
script=$here/../../backend/internal/capacity/testdata/lvm-vectors.sh
work=$(mktemp -d)
trap 'chmod -R u+w "$work" 2>/dev/null; rm -rf "$work"' EXIT
fails=0

stub() {
  cat >"$work/bin/stub" <<'STUB'
#!/usr/bin/env bash
cmd=$(basename "$0")
st=$STUB_STATE
# once NAME: true the first time NAME is called while FAIL_ONCE names it.
once() { [ "${FAIL_ONCE:-}" = "$1" ] && [ ! -e "$st/failed.$1" ] && touch "$st/failed.$1"; }
log() { echo "$cmd $*" >>"$STUB_LOG"; }
case $cmd in
  rm)
    for a in "$@"; do case $a in *.img) [ -z "${FAIL_RM:-}" ] || { log "$@"; echo "rm $a: denied" >&2; exit 1; } ;; esac; done
    log "$@"; exec /bin/rm "$@" ;;
  rmdir) log "$@"; [ -z "${FAIL_RMDIR:-}" ] || exit 1; exec /bin/rmdir "$@" ;;
  lvm) echo "  LVM version: stub" ;;
  losetup)
    if [ "$1" = -d ]; then
      log "$@"
      once detach && exit 1
      # A deferred detach: exit 0, the mapping stays.
      [ -n "${LAZY:-}" ] || /bin/rm -f "$st/loop.${2##*/}"
      exit 0
    fi
    if [ "$1" = -n ]; then # -n --raw -O BACK-INO,BACK-FILE -l DEV
      f=$st/loop.${6##*/}
      [ -e "$f" ] || exit 1
      cat "$f"; exit 0
    fi
    log "$@"
    n=$(cat "$st/loops" 2>/dev/null || echo 0); echo $((n + 1)) >"$st/loops"
    echo "$(stat -c %i -- "$3") $3" >"$st/loop.loop$n"
    # Another process detaches this device and attaches some other file under
    # the same name.
    if [ -n "${REASSIGN:-}" ] && [ "$n" = "${REASSIGN}" ]; then echo "999 /srv/other.img" >"$st/loop.loop$n"; fi
    echo "/dev/loop$n" ;;
  pvcreate)
    log "$@"
    for d in "$@"; do case $d in /dev/*) echo "$d" >>"$st/pvs" ;; esac; done ;;
  pvremove)
    log "$@"
    once pvremove && exit 5
    for d in "$@"; do
      case $d in /dev/*)
        if [ -e "$st/vg" ] && grep -qx -- "$d" "$st/vg.pvs"; then echo "  $d is in a volume group" >&2; exit 5; fi
        grep -qx -- "$d" "$st/pvs" || { echo "  $d is not a PV" >&2; exit 5; } ;;
      esac
    done
    for d in "$@"; do case $d in /dev/*) grep -vx -- "$d" "$st/pvs" >"$st/pvs.new" || true; mv "$st/pvs.new" "$st/pvs" ;; esac; done ;;
  vgcreate) # vgcreate -q -s 4M NAME PV...
    log "$@"
    [ -z "${FAIL_VGCREATE:-}" ] || { echo "already exists" >&2; exit 5; }
    echo "$4" >"$st/vg"; shift 4; printf '%s\n' "$@" >"$st/vg.pvs" ;;
  vgremove) # vgremove -q -y -f NAME
    log "$@"
    once vgremove && exit 5
    [ -e "$st/vg" ] && [ "$(cat "$st/vg")" = "$4" ] || { echo "  $4 not found" >&2; exit 5; }
    /bin/rm -f "$st/vg" "$st/vg.pvs"; echo "$4" >>"$st/removed" ;;
  vgs)
    if [ "$1" = --noheadings ]; then
      case $3 in
        pv_name) [ -n "${FOREIGN_PV:-}" ] && echo "  /dev/sdz"; sed 's/^/  /' "$st/vg.pvs" ;;
        *) n=$(wc -l <"$st/vg.pvs"); pe=${VG_PE:-$((n * 128))}; echo "  $pe ${VG_FREE:-$((pe - ${ALLOC:-102}))}" ;;
      esac
    else
      [ -n "${VG_EXISTS:-}" ] || exit 5
    fi ;;
  pvs) echo "  128" ;;
  lvcreate)
    log "$@"
    if [ "$1" = --test ]; then
      [ -z "${OPERR:-}" ] || { echo "  Device or resource busy" >&2; exit 5; }
      l=; prev=; for a in "$@"; do [ "$prev" = -l ] && l=$a; prev=$a; done
      [ "$l" -le 100 ] || { echo "  Insufficient suitable allocatable extents for logical volume t" >&2; exit 5; }
    fi ;;
  lvs) echo "  ${LVS_BYTES:-419430400}" ;;
esac
STUB
  chmod +x "$work/bin/stub"
  for c in lvm losetup pvcreate pvremove vgcreate vgremove vgs pvs lvcreate lvs rm rmdir; do ln -sf stub "$work/bin/$c"; done
}

# run NAME EXPECT_RC [VAR=value...]: one run of the script with fresh stubs.
run() {
  local name=$1 want=$2
  shift 2
  /bin/rm -rf "$work/bin" "$work/state" "$work/tmp"
  mkdir -p "$work/bin" "$work/state" "$work/tmp"
  : >"$work/log"
  : >"$work/state/pvs"
  stub
  set +e
  env "$@" PATH="$work/bin:$PATH" STUB_LOG="$work/log" STUB_STATE="$work/state" LVMVEC_TMPDIR="$work/tmp" \
    bash "$script" >"$work/out" 2>"$work/err"
  rc=$?
  set -e
  if { [ "$want" = 0 ] && [ $rc -ne 0 ]; } || { [ "$want" != 0 ] && [ $rc -eq 0 ]; }; then
    echo "FAIL $name: exit $rc"
    sed 's/^/  /' "$work/err"
    fails=$((fails + 1))
    return 1
  fi
}
check() { # NAME CONDITION-DESCRIPTION, then the test command
  local name=$1 what=$2
  shift 2
  if "$@"; then echo "ok   $name: $what"; else
    echo "FAIL $name: $what"
    sed 's/^/  log: /' "$work/log" | tail -20
    sed 's/^/  err: /' "$work/err" | tail -8
    fails=$((fails + 1))
  fi
}
count() { grep -c -- "^$1" "$work/log" || true; }
no() { [ "$(count "$1")" = 0 ]; }
times() { [ "$(count "$1")" = "$2" ]; }
images_kept() { ls "$work"/tmp/hc-lvmvec.*/pv0.img >/dev/null 2>&1; }
named() { grep -q -- "$1" "$work/err"; }

run "vgcreate fails" 1 FAIL_VGCREATE=1 && {
  check "vgcreate fails" "no vgremove" no vgremove
  check "vgcreate fails" "its PVs removed once" times pvremove 1
  check "vgcreate fails" "images removed" bash -c "! ls '$work'/tmp/hc-lvmvec.*/pv0.img 2>/dev/null"
}
run "name already taken" 1 VG_EXISTS=1 && {
  check "name already taken" "no vgcreate" no vgcreate
  check "name already taken" "no vgremove" no vgremove
}
run "operational lvcreate error" 1 OPERR=1 && {
  check "operational lvcreate error" "no measurement printed" test ! -s "$work/out"
  check "operational lvcreate error" "error named" named 'another reason'
  check "operational lvcreate error" "its group removed" times vgremove 1
}
run "foreign PV in the group" 1 FOREIGN_PV=1 && {
  check "foreign PV in the group" "no vgremove" no vgremove
  check "foreign PV in the group" "no pvremove" no pvremove
  check "foreign PV in the group" "no detach" no 'losetup -d'
  check "foreign PV in the group" "images kept and named" images_kept
  check "foreign PV in the group" "group named as left" named 'volume group: hcvec_'
}

# Each cleanup step that fails runs once: the exit trap does not repeat it.
run "vgremove fails once" 1 FAIL_ONCE=vgremove && {
  check "vgremove fails once" "one vgremove" times vgremove 1
  check "vgremove fails once" "no pvremove" no pvremove
  check "vgremove fails once" "images kept" images_kept
}
run "pvremove fails once" 1 FAIL_ONCE=pvremove && {
  check "pvremove fails once" "one pvremove" times pvremove 1
  check "pvremove fails once" "no detach" no 'losetup -d'
  check "pvremove fails once" "PVs named as left" named 'physical volumes: /dev/loop'
}
run "detach fails once" 1 FAIL_ONCE=detach && {
  check "detach fails once" "each device detached once" times 'losetup -d' 2
  check "detach fails once" "images kept" images_kept
  check "detach fails once" "device named as left" named 'loop devices: /dev/loop0'
}
run "image removal fails" 1 FAIL_RM=1 && {
  check "image removal fails" "named" named 'could not remove .*pv0.img'
  check "image removal fails" "one attempt per image" times 'rm -f -- .*pv0.img' 1
}
run "directory removal fails" 1 FAIL_RMDIR=1 && {
  check "directory removal fails" "nine measurements still printed" test "$(wc -l <"$work/out")" = 9
  check "directory removal fails" "named" named 'could not remove .*hc-lvmvec'
}

# A loop device that changed hands is never written to, removed or detached.
run "loop reassigned before pvcreate" 1 REASSIGN=1 && {
  check "loop reassigned before pvcreate" "no pvcreate" no pvcreate
  check "loop reassigned before pvcreate" "reassigned device not detached" no 'losetup -d /dev/loop1'
  check "loop reassigned before pvcreate" "named" named 'loop1 is no longer attached'
}
# A detach that exits 0 but leaves the mapping keeps the image.
run "deferred detach" 1 LAZY=1 && {
  check "deferred detach" "images kept" images_kept
  check "deferred detach" "named" named 'could not confirm /dev/loop0 detached'
}

# Impossible measurements stop the run before anything is printed.
for m in "zero size:LVS_BYTES=0" "not extent-aligned:LVS_BYTES=419430401" "short of the request:LVS_BYTES=415236096" \
  "a stripe over:LVS_BYTES=427819008" "more free than exists:VG_FREE=1000" \
  "group larger than its PVs:VG_PE=512" "less allocated than the LV:ALLOC=50"; do
  name=${m%%:*}
  # shellcheck disable=SC2086
  run "measurement $name" 1 ${m#*:} && {
    check "measurement $name" "nothing printed" test ! -s "$work/out"
    check "measurement $name" "its group removed" times vgremove 1
  }
done

if run "all cases" 0; then
  check "all cases" "nine measurements" test "$(wc -l <"$work/out")" = 9
  check "all cases" "every measurement is the stub's capacity" \
    bash -c "[ \"\$(grep -c '\"max_le\":100,\"real_le\":100,\"allocated_pe\":102}\$' '$work/out')\" = 9 ]"
  check "all cases" "every lvcreate passes --alloc normal" bash -c "! grep '^lvcreate' '$work/log' | grep -qv -- '--alloc normal'"
  check "all cases" "nine groups created" times vgcreate 9
  check "all cases" "each created group removed" \
    bash -c "diff <(grep '^vgcreate' '$work/log' | awk '{print \$5}') '$work/state/removed'"
  check "all cases" "nine vgremoves" times vgremove 9
  check "all cases" "each pvremove right after its vgremove" \
    bash -c "[ \"\$(grep -E '^(vgremove|pvremove)' '$work/log' | awk '{print \$1}' | paste -sd' ')\" = \"\$(yes 'vgremove pvremove' | head -9 | paste -sd' ')\" ]"
  check "all cases" "detaches only after the pvremove of their case" \
    bash -c "[ \"\$(grep -E '^(vgcreate|pvremove|losetup -d)' '$work/log' | awk '{print \$1}' | uniq | paste -sd' ')\" = \"\$(yes 'vgcreate pvremove losetup' | head -9 | paste -sd' ')\" ]"
  check "all cases" "no PV left" test ! -s "$work/state/pvs"
  check "all cases" "no loop device left" bash -c "! ls '$work'/state/loop.loop* 2>/dev/null"
  check "all cases" "private directory removed" bash -c "[ -z \"\$(ls -A '$work/tmp')\" ]"
fi
[ $fails -eq 0 ] || {
  echo "$fails failure(s)"
  exit 1
}
echo "lvm-vectors: all checks passed"
