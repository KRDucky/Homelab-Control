<!--
SPDX-FileCopyrightText: 2026 The Homelab Control Authors

SPDX-License-Identifier: GPL-3.0-or-later
-->

# M11 live firewall ruleset (hc-net-probe): disposable-VM end-to-end

Tested artifact: `homelab-control_0.1.0+dev.1+201+g63c085f_amd64.deb` (sha256
`7ebf5d2853cd1318a7572b9e6f7546a60b647849cb455cbe8dc73c4406379e39`), built by Jenkins
`Homelab-Control-prepush` build 8 from branch commit `38807daf` merged with `main` (`63c085fc`). All
build-8 stages passed and its Graphify stage was `complete` at `63c085fc`.

Guests were qcow2 overlays of preserved base images (pool `claude-vms-zfs`), with cloud-init, per-VM client and
pinned host keys and autostart off, and were shut down by ACPI after the run. Fixtures existed only in the
guests: ufw active with two rules on Ubuntu, and a saved `/etc/nftables.conf` loaded by `nftables.service` on Debian.

| Guest | Version | Kernel | dpkg / apt / systemd | nft | Result |
|---|---|---|---|---|---|
| `m11-live-38807daf-ubuntu-b` | Ubuntu 26.04.1 LTS | 7.0.0-43-generic | 1.23.7 / 3.2.1 / 259.9 | 1.1.6 | 21/21 |
| `m11-live-38807daf-debian-c` | Debian 13 (trixie), UEFI | 6.12.118+deb13-amd64 | 1.22.22 / 3.0.4 / 257.13 | 1.1.3 | 21/21 |

Each check compares the API with an independent observation in the guest:

- Helper not enabled (package default): `GET /api/v1/firewall` is 200; the saved view names the active backend
  (ufw / nftables); `live.available` is false and the reason names `homelab-control-net-probe.socket`.
- After `systemctl enable --now homelab-control-net-probe.socket`: `live.available` is true. Tables, chains with
  hook and policy, and the rule count equal `nft -j list ruleset`. The text equals `nft list ruleset`. The nft
  version is reported. Ubuntu: 2 tables and 173 rules, including ufw's `ufw-user-input` chain and the 8443 rule.
  Debian: 1 table and 4 rules, including the saved `comment "ssh"` rule.
- Live, not saved config: a table added with `nft add table` appears on the next read.
- 403 for a user without `networking.firewall.read`.
- Unit as packaged (`systemctl show`): `CapabilityBoundingSet=cap_net_admin`,
  `RestrictAddressFamilies=AF_NETLINK AF_UNIX`, `IPAddressDeny` all addresses, `PrivateDevices=yes`,
  `PrivateNetwork=no` (host namespace).
- Opt-out: with `/etc/homelab-control/net-probe.enabled` removed, the helper does not start; the page is
  still 200 with `live.available` false.
- The helper changed nothing: the ruleset after the run equals the one before.
- The audit record has the backend only, no rule text.

Harness findings (not product defects), fixed before the recorded runs:

- `nft list ruleset` prints live packet/byte counters (ufw: 173 `counter` statements), so two reads differ. The
  text comparisons normalize the counter values; the first Ubuntu run (`m11-live-38807daf-ubuntu`, 19/21) failed
  only on those two comparisons, with equal lengths.
- Without OS detection (`virt-install` fell back to `--osinfo generic`), the Debian guest got an e1000 NIC and an
  IDE CD-ROM, for which the Debian cloud kernel has no drivers: no cloud-init seed, no network
  (`-debian`, `-debian-b`). The harness now pins `model=virtio` and `bus=sata`.

Not covered: iptables-legacy rules (not read by design), firewalld (not installed in these guests), the Web UI
in a browser (unit tests only). Not M11 acceptance.

Evidence on the VM host: `/mnt/tank/claude-vms/artifacts/m11-live-38807daf/` (harness, per-guest `check.log`,
`evidence/*.json`, `journal.txt`, `guest-facts.txt`, base image checksums). The guests are shut off; their
disks and definitions are kept.
