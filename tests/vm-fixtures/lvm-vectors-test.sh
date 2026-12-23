#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 The Homelab Control Authors
# SPDX-License-Identifier: GPL-3.0-or-later
#
# Runs backend/internal/capacity/testdata/lvm-vectors.sh against stub LVM and
# losetup commands (no root, no devices) and checks its failure paths: it
# never removes a volume group it did not create, never reads an operational
# lvcreate error as a capacity limit, passes --alloc normal, and keeps what it
# could not detach.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
script=$here/../../backend/internal/capacity/testdata/lvm-vectors.sh
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
fails=0

stub() {
  cat >"$work/bin/stub" <<'STUB'
#!/usr/bin/env bash
cmd=$(basename "$0")
echo "$cmd $*" >>"$STUB_LOG"
st=$STUB_STATE
case $cmd in
  lvm) echo "  LVM version: stub" ;;
  losetup)
    if [ "$1" = -d ]; then
      [ -z "${FAIL_DETACH:-}" ] || exit 1
      grep -vx -- "$2" "$st/attached" >"$st/a.new" || true; mv "$st/a.new" "$st/attached"; exit 0
    fi
    n=$(cat "$st/loops" 2>/dev/null || echo 0); echo $((n + 1)) >"$st/loops"
    echo "/dev/loop$n"; echo "/dev/loop$n" >>"$st/attached" ;;
  pvcreate | pvremove) ;;
  vgcreate) [ -z "${FAIL_VGCREATE:-}" ] || { echo "already exists" >&2; exit 5; }; echo "$3" >"$st/vg" ;;
  vgs)
    if [ "$1" = --noheadings ]; then
      case $3 in
        pv_name) [ -n "${FOREIGN_PV:-}" ] && echo "  /dev/sdz"; cat "$st/attached" ;;
        *) echo "  512 2" ;;
      esac
    else
      [ -n "${VG_EXISTS:-}" ] || exit 5
    fi ;;
  pvs) echo "  128" ;;
  lvcreate)
    if [ "$1" = --test ]; then
      [ -z "${OPERR:-}" ] || { echo "  Device or resource busy" >&2; exit 5; }
      l=; prev=; for a in "$@"; do [ "$prev" = -l ] && l=$a; prev=$a; done
      [ "$l" -le 100 ] || { echo "  Insufficient suitable allocatable extents for logical volume t" >&2; exit 5; }
    fi ;;
  lvs) echo "  419430400" ;;
  vgremove) ;;
esac
STUB
  chmod +x "$work/bin/stub"
  for c in lvm losetup pvcreate pvremove vgcreate vgremove vgs pvs lvcreate lvs; do ln -sf stub "$work/bin/$c"; done
}

# run NAME EXPECT_RC [VAR=value...]: one run of the script with fresh stubs.
run() {
  local name=$1 want=$2; shift 2
  rm -rf "$work/bin" "$work/state" "$work/tmp"; mkdir -p "$work/bin" "$work/state" "$work/tmp"
  : >"$work/log"; stub
  set +e
  env "$@" PATH="$work/bin:$PATH" STUB_LOG="$work/log" STUB_STATE="$work/state" LVMVEC_TMPDIR="$work/tmp" \
    bash "$script" >"$work/out" 2>"$work/err"
  rc=$?
  set -e
  if { [ "$want" = 0 ] && [ $rc -ne 0 ]; } || { [ "$want" != 0 ] && [ $rc -eq 0 ]; }; then
    echo "FAIL $name: exit $rc"; sed 's/^/  /' "$work/err"; fails=$((fails + 1)); return 1
  fi
}
check() { # NAME CONDITION-DESCRIPTION, then the test command
  local name=$1 what=$2; shift 2
  if "$@"; then echo "ok   $name: $what"; else echo "FAIL $name: $what"; fails=$((fails + 1)); fi
}
no_vgremove() { ! grep -q '^vgremove' "$work/log"; }

run "vgcreate fails" 1 FAIL_VGCREATE=1 && check "vgcreate fails" "no vgremove" no_vgremove
run "name already taken" 1 VG_EXISTS=1 && {
  check "name already taken" "no vgcreate" bash -c "! grep -q '^vgcreate' '$work/log'"
  check "name already taken" "no vgremove" no_vgremove
}
run "operational lvcreate error" 1 OPERR=1 && {
  check "operational lvcreate error" "no measurement printed" test ! -s "$work/out"
  check "operational lvcreate error" "error named" grep -q 'another reason' "$work/err"
}
run "foreign PV in the group" 1 FOREIGN_PV=1 && check "foreign PV in the group" "no vgremove" no_vgremove
run "detach fails" 1 FAIL_DETACH=1 && {
  check "detach fails" "images kept" bash -c "ls '$work'/tmp/hc-lvmvec.*/pv0.img >/dev/null"
}
if run "all cases" 0; then
  check "all cases" "nine measurements" test "$(wc -l <"$work/out")" = 9
  check "all cases" "max_le is the stub's capacity" grep -q '"max_le":100,' "$work/out"
  check "all cases" "every lvcreate passes --alloc normal" bash -c "! grep '^lvcreate' '$work/log' | grep -qv -- '--alloc normal'"
  check "all cases" "vgremove only on its own group" bash -c "! grep '^vgremove' '$work/log' | grep -qv ' hcvec_[0-9a-f]\{12\}\$'"
  check "all cases" "private directory removed" bash -c "[ -z \"\$(ls -A '$work/tmp')\" ]"
fi
[ $fails -eq 0 ] || { echo "$fails failure(s)"; exit 1; }
echo "lvm-vectors: all checks passed"
