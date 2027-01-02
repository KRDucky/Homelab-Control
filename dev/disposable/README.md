# Disposable development environment

Two supported disposable environments. **Never run these scripts on a production host.**

Use `make systemd-smoke` for Ubuntu 26.10 Server package smoke by default.
Use `REL=resolute` or `REL=jammy` for compatibility. The browser script uses the same
selector after smoke creates its image. For upgrade, pass `stonking new.deb --upgrade old.deb`
to `systemd-container.sh` after checking the published old package hash.
The browser runs on the 26.04 CI host against a 26.10 server container. Keep its image ID
and the smoke job's PID 1 state. The imported rootfs uses a moving Ubuntu archive and may
be cached. Its image ID identifies the selected layers, without proving signed Server origin.
These checks do not replace [installed VM testing](../vm/README.md).

## 1. Disposable container (what M0 was verified in)
Use Debian 13 (trixie) with the exact tools in `packaging/release/toolchain.env`, curl and
(optionally) Python Playwright:

```bash
make build
# Homelab Control API + browser e2e, as an unprivileged user:
tests/integration/run-hc-e2e.sh
```
M0 evidence (Ubuntu 24.04 container, 2026-10-15) is in `docs/evidence/`.

## 2. Disposable VM (recommended on your workstation)
See `../vm/README.md` — libvirt (qemu:///system) harness with the `hc-test` pool, Ubuntu 22.04/26.04/26.10 cloud images (replaces the M0 Vagrantfile, which was never executed)
(no hypervisor was available in the build environment).

## Storage testing rule
Storage work (M5+) uses loop devices, sparse files and VM virtual disks only. None of these scripts
create, partition or format anything.
