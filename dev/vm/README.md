# Disposable libvirt VMs for M1 validation (workstation)

Replaces the earlier Vagrantfile (never run; it used libvirt's default storage pool). Everything here
runs as your normal user against `qemu:///system`; nothing uses `sudo` on the host.

**Status:** verified 2026-10-16 on the owner's CachyOS/KVM workstation with Ubuntu 26.04 (full M1 suite
green; evidence `docs/evidence/m1/vm-26.04/`).

## Safety limits (enforced by `hc-vm.sh`, not just documented)
- VM and volume names must start with `hc-test-`.
- Disks are volumes in the existing **`hc-test`** pool only; no host block devices, no other paths.
  The pool is never created, changed or deleted by the scripts.
- Network: libvirt `default` (NAT) only. Inside the guest, hc-api listens on loopback only.
- `destroy` refuses domains without the harness's metadata marker or with any disk outside `hc-test`,
  and needs `--yes`. Existing VMs are never touched.
- Ubuntu cloud images come only from `cloud-images.ubuntu.com`, and are used only after `SHA256SUMS`
  carries a valid signature from the pinned Ubuntu cloud-image key
  (`D2EB 4462 6FDD C30B 513D 5BB7 1A5D 6C4C 7DB8 7C81`) and the image matches its checksum.
- Harness state (images, SSH key, seed ISOs, GPG keyring) lives in `.dev/vm/` (git-ignored).

## 1. One-time host prerequisites (CachyOS / Arch) — you run these
```bash
sudo pacman -S --needed libvirt qemu-base virt-install cloud-image-utils gnupg openssh dpkg go nodejs npm make
sudo usermod -aG libvirt "$USER"          # log out/in afterwards
virsh -c qemu:///system pool-info hc-test  # must exist and be active (create it yourself)
virsh -c qemu:///system net-info default   # must be active
```
### Host firewall
With **ufw** active (CachyOS default in some setups), guests on `default` get no DHCP lease: ufw's input
policy drops their requests on `virbr0` (found on the first workstation run, 2026-10-16). Allow only the
libvirt bridge, and undo with `sudo ufw delete …` using the same arguments:
```bash
sudo ufw allow in on virbr0 to any port 67 proto udp comment 'libvirt DHCP'
sudo ufw allow in on virbr0 to any port 53 comment 'libvirt DNS'
sudo ufw route allow in on virbr0     # only if `ufw status verbose` shows "deny (routed)"
sudo ufw route allow out on virbr0
```
`hc-vm.sh preflight` prints a note when ufw is active.

`cloud-image-utils` provides `cloud-localds`; `xorriso` or `cdrtools` (`mkisofs`) also work.
`dpkg` provides `dpkg-deb` for building the `.deb` on Arch.

## 2. Build the package
```bash
cd ~/Projects/Homelab-Control
make deps && make deb            # needs Go >= 1.24, Node >= 22; output: build/homelab-control_*.deb
```
Or download the `build` artifact of a green CI run with `gh run download <run-id> -n build -D build/`.

## 3. Run the whole M1 validation (one command)
```bash
dev/vm/run-m1-validation.sh hc-test-u2610 26.10 build/homelab-control_*.deb
# Compatibility runs use distinct guests, e.g. hc-test-u2604 26.04 and hc-test-u2204 22.04.
# HC_VM_POOL=<existing pool> uses another libvirt pool instead of hc-test (the script never creates one).
```
This runs `hc-vm.sh preflight`, creates `hc-test-u2610` if absent (4 GiB RAM, 2 vCPU, 20 GiB qcow2
overlay on the verified cloud image, cloud-init user `hc` with a harness-only SSH key), stages the
package and tests, and runs `guest-validate.sh` as root in the guest:

| Step | What it verifies |
|---|---|
| 1. systemd smoke + M1 checks | install does not enable anything; hc-api runs as `homelab-control` with an empty effective capability set; `systemd-analyze security` exposure for all units; **broker socket activation** (socket unit active, `/run/homelab-control/broker.sock` mode 660 `root:homelab-control`, broker service active after the first client connection, runs as root with CapEff = CAP_SETUID\|CAP_SETGID only and NoNewPrivs, other local users refused); login, `__Host-` cookie, CSRF, every M1 API route and scope; the removed Legacy Webmin route answers 404; graceful degradation when the broker stops; remove + purge |
| 2. rollback | `apt remove` stops everything, frees port 9180 and the broker socket but keeps config; reinstall reuses accounts and does not auto-enable; `apt purge` deletes `/etc/homelab-control` |
| 3. browser e2e + axe | Playwright Chromium against the packaged stack: navigation, Services, Hardware, mobile layout, history/deep links, broker-stopped degradation, no CSP violations; axe-core WCAG 2.1 A/AA on each page (serious/critical = fail; axe missing = fail) |
| 4. final removal | package purged; no processes, units or listener left |

Results land in `docs/evidence/m1/vm-26.10-<UTC>/` (`SUMMARY.txt`, per-step logs, screenshots, `axe-report.json`,
`environment.txt`, `host-environment.txt`). The script exits non-zero if any step fails.

## 4. Manual inspection and individual commands
```bash
dev/vm/hc-vm.sh status                     # hc-test-* domains and hc-test volumes
dev/vm/hc-vm.sh ssh hc-test-u2610          # shell in the guest
dev/vm/hc-vm.sh ssh hc-test-u2610 'sudo systemctl status homelab-control-broker.socket'
dev/vm/hc-vm.sh ssh hc-test-u2610 'sudo journalctl -u "homelab-control*" --no-pager | tail -50'
```

## 5. Rollback and cleanup
- **Inside the guest** (what a real host would do): `sudo apt remove homelab-control` keeps
  `/etc/homelab-control`; `sudo apt purge homelab-control` removes it; see `docs/dev/REMOVAL.md`.
- **The VM itself:** `dev/vm/hc-vm.sh destroy hc-test-u2610 --yes` removes the domain, its overlay and
  seed volumes; the verified base image volume `hc-test-base-ubuntu-26.10.qcow2` is kept for reuse
  (`virsh -c qemu:///system vol-delete --pool hc-test hc-test-base-ubuntu-26.10.qcow2` to drop it).

## Other releases
This Ubuntu cloud-image harness accepts 22.04, 26.04 and 26.10. Ubuntu 26.10 Server is primary.
For each task use a fresh verified disposable guest and record task, source SHA, package hash,
signed Server image and actual backing image digest, guest identity, commands and results.
A retained pool volume must be independently matched to the signed image before reuse.
The local VERIFIED file alone does not prove which image backs a retained guest.
Use a separate clean 26.10 Server guest for the upgrade path. Verify the old package against
the published SHA256SUMS before running tests/packaging/upgrade-test.sh with the old and new
absolute package paths inside that guest. Keep the service and browser evidence from the
installed package alongside the upgrade log. Hosted and container results cannot replace this gate.
This harness supports Ubuntu only. It has no Debian image or selector. A separate
verified disposable Debian 13 guest is mandatory for installed-package validation.
Record the verified image origin and digest, guest OS, source revision, package digest
and installed test results separately. Never relabel prior evidence.

## Separate Ubuntu 26.10 Server upgrade checklist

1. Record the task, reviewed source SHA and exact new amd64 package SHA256. Obtain the
   published v0.1.0-dev.1 amd64 package and check SHA256
   `61630d4b03cc492b8aa81272d675d5697c309361b1a9afb162031b891d0e5978`.
   Use a fresh disposable guest with no previous installation, separate from the M1 guest.
2. From the reviewed checkout run `dev/vm/hc-vm.sh create hc-test-upgrade2610 26.10`.
   Capture `dev/vm/hc-vm.sh verify-disk hc-test-upgrade2610 26.10` immediately before staging.
   Require exit zero, the pinned signature, exact Server image digest and matching live chain.
   The harness requires a local directory pool, readable regular files, an absolute backing
   path and complete live XML. Stop if checks fail. Do not change permissions or force locks.
3. Via `dev/vm/hc-vm.sh ssh hc-test-upgrade2610`, confirm the disposable marker, VM
   virtualization, systemd PID 1 and Ubuntu 26.10 stonking. Create a new private
   `/home/hc/upgrade` directory with subdirectories `tests/packaging` and `tests/systemd`.
   Use `dev/vm/hc-vm.sh copy hc-test-upgrade2610 FILE -- DESTINATION` for each file.
   Stage the two packages as `old.deb` and `new.deb` there, plus the reviewed scripts
   `tests/packaging/upgrade-test.sh` and `tests/systemd/smoke-user.sh` at those relative paths.
4. Inside that guest only, compare all four file hashes to the host records. From
   `/home/hc/upgrade`, run `sudo apt-get update --error-on=any` then
   `sudo bash tests/packaging/upgrade-test.sh "$PWD/old.deb" "$PWD/new.deb"`.
   Stop on any failure. Capture both exit codes and sanitized logs. Require zero failures,
   installed target version, preserved configuration, login, restart persistence and audit checks.
5. File the logs with guest OS, source and package identity, service and browser results for this
   task. Do not reuse another guest's results. Leave guest cleanup to the authorized operator.


## Refusals and incomplete evidence

Creation checks the signed base and overlay header, renders a private inactive KVM
definition with a fresh UUID, then checks its marker, network, disk and seed mapping.
The same XML goes to definition and launch. A running guest must also pass the live
UUID, block list and backing chain checks before the first SSH wait. The driver
rechecks the live disks before staging. Serialize provisioning in the dedicated pool.

A refusal can leave volumes, a stopped definition or a running guest. The validation
driver never automatically stops, deletes or replaces them. Run
`dev/vm/hc-vm.sh diagnose hc-test-example` with the actual name. Check the marker,
UUID and disk paths against the intended guest with the operator. Leave uncertain
resources untouched and avoid console or SSH access until verified.

If collection fails, the driver prints the location of a private temporary
`status.txt` containing the phase, exit codes, disk evidence and console digest
when available. Save that file privately before temporary cleanup. Incomplete runs
cannot supply acceptance evidence. A failed guest keeps its original exit code.

The host accepts up to 16 MiB of console text and a 128 MiB uncompressed tar
stream. The latter allows 96 MiB for logs, journals and screenshots plus space
for headers and padding. At most 2,048 files and directories combined may be
staged to limit small-file overhead. These are safety budgets, not measured
workload sizes. Excess output fails collection, even after a valid summary.
An interrupted SSH producer may report a pipe or transport error instead of a
guest exit code. An observed nonzero validation exit takes priority.

Before each stream, the temporary filesystem must have room for its full cap
plus 64 MiB of headroom for diagnostics and filesystem overhead. After both
streams, the destination filesystem must still fit the actual payload, another
16 MiB for the console, 1 MiB for host metadata, 8 KiB per entry and the same
64 MiB headroom. On a shared volume the temporary files already count against
free space. Checks assume normal local allocation, sufficient inodes, trusted
host metadata and no competing writers or tighter quotas. They do not reserve
blocks. Keep console redirection and retained runs within your own disk budget.
