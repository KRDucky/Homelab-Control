<!--
SPDX-FileCopyrightText: 2026 The Homelab Control Authors

SPDX-License-Identifier: GPL-3.0-or-later
-->

# M9-2 guided drive replacement (hc-storage-replace): disposable-VM end-to-end

Validated, not owner-accepted. Acceptance and production activation stay owner decisions.

## Tested artifacts

The GitHub Actions `build` artifact of PR #210 at `1b98a8bd` (run 46614518552; GitHub's merge ref of that commit
with `main`): `homelab-control_0.1.0+dev.1+205+ga8c6d80_amd64.deb`, sha256
`05b766c6b7e77727034941a4f47e52738192a47f72685f28b1b20fee09b11c01`. `main` has the same code since #210
merged (`3640b885`). All 13 CI jobs passed, and the Graphify review was `complete` at `1b98a8bd`.

The control runs used the PR #210 build at `a2854b80` (`0.1.0+dev.1+204+g8fb5d6b`, sha256
`0b080ca6d2dd60e3b4bdb5fec43096ce72b34da4b23cdfea496a9c37fca484c8`). That build has the probe retry but not
`KillMode=process`.

## Setup

Each guest was a qcow2 overlay of a preserved base image in pool `claude-vms-zfs`, using cloud-init, a per-VM
client key, a pinned host key and autostart off. It was shut down by ACPI after the run, and its disks were kept.
Each guest had 11 virtual 2 GiB data disks with fixed serials (`/dev/disk/by-id/virtio-<serial>`):

- **md RAID1:** HCMD1 and HCMD2. HCMDNEW is the new disk.
- **Btrfs RAID1:** HCBT1 and HCBT2, mounted at `/srv/bt` from fstab with 400 MiB of data. HCBTNEW is the new disk.
- **ZFS mirror `tank` (Ubuntu only):** HCZ1 and HCZ2. HCZNEW is the new disk.
- **HCUSED:** an unmounted ext4.
- **HCSTALE:** ext4 is written during the check while udev's queue is stopped.

The package was installed, `storage-probe` and `storage-replace` were enabled, and the guest was rebooted.
`admin` has `storage.replace`; `reader` does not.

| Guest | Version | Kernel | dpkg / apt / systemd | Build | Result |
|---|---|---|---|---|---|
| `m9r-1b98a8bd-ubuntu-b` | Ubuntu 26.04.1 LTS | 7.0.0-43-generic | 1.23.7 / 3.2.1 / 259.9 | `1b98a8bd` | 31/31 |
| `m9r-1b98a8bd-debian-b` | Debian 13 (trixie), UEFI | 6.12.118+deb13-amd64 | 1.22.22 / 3.0.4 / 257.13 | `1b98a8bd` | 27/27 (no ZFS) |
| `m9r-a2854b80-ubuntu-ctl3` | Ubuntu 26.04.1 LTS | 7.0.0-43-generic | as above | `a2854b80` | 29/31 (control) |
| `m9r-a2854b80-debian-ctl2` | Debian 13 (trixie), UEFI | 6.12.118+deb13-amd64 | as above | `a2854b80` | 27/27 (control) |

The mdadm, btrfs-progs and OpenZFS versions in the guests were not recorded.

## What was checked

Every result is compared with the tool's own view in the guest.

**md RAID1:**
- A member is failed with `mdadm --fail`.
- A plan and a review return a plan token and `mdadm --remove` then `--add`.
- A wrong typed serial runs nothing, and a used token is refused.
- Apply succeeds, and `mdadm --detail` shows the array clean with the new disk active.
- On Debian the array assembles as `/dev/md127`, and the API takes that name.

**Btrfs RAID1:**
- The review returns `btrfs replace start -r`.
- Apply succeeds.
- `btrfs replace status` reports finished, `btrfs filesystem show` lists the new disk and not the old one, and a scrub afterwards is clean.
- The kernel logs `dev_replace ... finished`.

**ZFS mirror (Ubuntu):**
- Apply runs `zpool replace`.
- `zpool status` shows the resilver finished onto the new disk.

**Refusals:**
- A disk with an unmounted ext4 fails `new-unused`, and its review is refused without a token.
- **HCSTALE:** `lsblk -dno FSTYPE` is empty while `wipefs --no-act` shows ext4. The review is refused by `new-blank-direct`; `lsblk` alone would have called the disk blank.
- `reader` gets 403.
- With `/etc/homelab-control/storage-replace.enabled` moved away, the review is unavailable (503).

**Records:** the audit has `storage.replace.apply` with `technology=...` only, with no disk names. The operations
journal has each replacement.

## Findings fixed during validation

Each finding has a regression test that fails without its fix.

| Finding (first seen) | Cause | Fix |
|---|---|---|
| Every plan: "no disk named virtio-... is present" | `hc-api` runs with `PrivateDevices=yes` and cannot read `/dev/disk/by-id` | The full storage probe returns the by-id names (#208) |
| Every plan: "... is a block, not a whole disk" | The inventory's whole-disk kind is `block`; the planner expected `disk` | `storageinfo.KindBlock` (#208) |
| A second plan within 30 s lost the disk | The broker allows one full probe per 30 s | A plan reuses a probe up to 2 min old (#208) |
| A blank check from `lsblk` alone | `lsblk` reports the udev database, which can be stale or miss labels | Read the disk itself (exclusive open, `wipefs --no-act`, sysfs, first and last MiB) (#208) |
| Every review: "no mdadm --detail report" | storageprobe admits one Run per second per process, and the helper probes twice | Retry after the interval; probe errors go into the notes (#210) |
| Btrfs replace "canceled at 0.0%" (Ubuntu) | The detached `btrfs replace` child was killed when the oneshot unit stopped; the kernel logged `btrfs_scrub_dev ... failed -4` | `KillMode=process` (#210) |

The Ubuntu control (`a2854b80`, same 400 MiB) reproduced the cancel (`failed -4`), and `1b98a8bd` finished it.
The Debian control did not reproduce it.

## Mistakes in the test harness, not the product

- One run used 1 GiB of Btrfs data on the 2 GiB RAID1. The replace failed with ENOSPC (`failed setting block
  group ro: -28`). The data was set to 400 MiB.
- One Ubuntu control VM never answered SSH. It was shut down and the control was rerun as `-ctl3`.

## Not covered

- Real hardware and SATA, SAS or NVMe disks. The guests used virtio disks.
- md members that are partitions, because copying the partition table is not run.
- A replacement larger than a few hundred MiB.
- Fedora and Arch, which are out of scope for this release.

Per-guest `check.log`, `kernel-btrfs.txt`, `journal.txt`, `evidence/*.json`, `deb.sha256` and the harness are kept
on the test host under `/mnt/tank/claude-vms/artifacts/m9-replace-652b2216/`.
