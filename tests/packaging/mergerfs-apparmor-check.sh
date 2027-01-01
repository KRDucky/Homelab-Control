#!/bin/sh
# SPDX-FileCopyrightText: 2027 The Homelab Control Authors
# SPDX-License-Identifier: GPL-3.0-or-later
set -eu
cd "$(dirname "$0")/../.."
case "$#:${1:-}" in
  1:--offline)
    profile=packaging/debian/apparmor/usr.lib.homelab-control.hc-mergerfs-apply
    for abi in 4.0 5.0; do
      apparmor_parser -Q -K -M "/etc/apparmor.d/abi/$abi" "$profile" || {
        echo "Check the parser, ABI $abi data and candidate profile. Nothing loaded." >&2
        exit 1
      }
      echo "Parsed ABI $abi offline. Enforcement unverified."
    done ;;
  1:--installed)
    exec python3 -I -B tests/vm-fixtures/mergerfs-apparmor/installed.py ;;
  *) echo "Usage: $0 --offline | --installed" >&2; exit 2 ;;
esac
