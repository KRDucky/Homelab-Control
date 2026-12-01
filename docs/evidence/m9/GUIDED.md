# M9 guided drive swap: disposable-VM evidence (2026-12-01)

Tested commit `6eb9b8a9` (PR #212), the `.deb` built by GitHub Actions run 46679742423
(`homelab-control 0.1.0+dev.1+207+g1a60610`, sha256 `cb95596d…7811`), installed on fresh disposable VMs.
Not M9 acceptance.

## What the run does

The guest script makes the same API calls as the Storage page's guide and applies the guide's own
"rebuild done" rules (`frontend/app/src/driveSwap.ts`). The host acts as the user:

1. **Before**: the new disks are not attached. For each technology `POST /storage/replace/locate`
   on the old disk must name exactly its pool, array or filesystem and member.
2. **Insert**: the host attaches the new disk live (`virsh attach-disk --live`, virtio, its own serial).
   The new disk must appear in `GET /storage` while the old one stays; then plan (new disk given as
   `serial:…`), review, step-up and apply; then poll until the guide's rule says the rebuild is done,
   with no poll reporting a problem.
3. **Remove**: the host detaches the old disk live (`virsh detach-disk --live`). It must disappear from
   the inventory, the new disk must stay, and the guest tools must show a healthy result:
   `mdadm --detail` clean with 2 active devices; `btrfs filesystem show` with no missing device, plus a
   20 MiB write and clean `btrfs device stats -c`; `zpool status -x` healthy with the new disk in and
   the old one out.
4. The audit log has `storage.replace.locate`.

md's old member is failed first (`mdadm --fail`), so md is a real degraded-array recovery. Btrfs and
ZFS are planned swaps with the old disk still online.

## Results at 6eb9b8a9

| Guest | Kernel | Tools | Result |
|---|---|---|---|
| Ubuntu 26.04.1 LTS (BIOS) | 7.0.0-43-generic | mdadm 4.5-5ubuntu1.1, btrfs-progs 6.17.1, zfsutils-linux 2.4.1 | **37/37** (md, Btrfs, ZFS) |
| Debian 13 (UEFI) | 6.12.118+deb13-amd64 | mdadm 4.4-11+deb13u1, btrfs-progs 6.14-1 | **26/26** (md, Btrfs; no ZFS in the image) |

Both runs reused a kernel name for a new disk: the new Btrfs disk came up as `vdc`, the name of
the md disk pulled one step earlier, and on Ubuntu the new ZFS disk came up as `vde`, the pulled
Btrfs disk's name. Both were planned with the right by-id name (`virtio-HCBTNEW`, `virtio-HCZNEW`).
The only kernel errors are the md member failure the test injects.

## Findings fixed on the way

| Run | Finding | Fix |
|---|---|---|
| local flow | A plan right after the drive was inserted failed with "probe storage first": the broker allows one full probe per 30 s and the reused probe predates the drive. | `11b90b50`: the plan waits (up to about 35 s) for a probe that lists every current disk. |
| Debian 13 at `11b90b50` (25/26) | The new Btrfs disk reused the name `vdc`. The reused probe still described the pulled md disk under that name, so the plan named the new disk `virtio-HCMD2` and refused it as a RAID member (failing safe). Ubuntu at the same commit passed 37/37 by chance of naming and timing. | `6eb9b8a9`: a probe is reused only if each disk's row is the same disk (serial, else size). Regression test `TestReplacePlanDoesNotReuseAProbeOfAPulledDiskWithTheSameName` fails on the old code. |

## Not covered

- Swapping in the same bay (old drive removed before the new one goes in).
- The guide's screens in a real browser on the VMs; the UI is covered by component-flow tests
  (`driveSwapFlow.test.tsx`) against a fake host.
- Physical bays: the bay shown is the manual assignment, marked unverified.

Raw evidence (logs, API responses, rebuild polls, kernel and journal excerpts):
`/mnt/tank/claude-vms/artifacts/m9-guided/m9g-6eb9b8a9-{ubuntu,debian}/` and, for the failed run,
`m9g-11b90b50-{ubuntu,debian}/` on the test host. The VMs are shut off, with autostart off.
