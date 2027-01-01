# SPDX-FileCopyrightText: 2027 The Homelab Control Authors
# SPDX-License-Identifier: GPL-3.0-or-later
"""Read-only Debian/Ubuntu diagnostic. No activation, reload or repair."""
from pathlib import Path
import os
import subprocess
import sys

ROOT = Path(__file__).resolve().parents[3]
NAME = "hc-mergerfs-apply"
BASE = "homelab-control-mergerfs-apply"
UNIT = BASE + "@.service"
SOCKET = BASE + ".socket"
DROP = UNIT + ".d/apparmor.conf"
PROFILE = "usr.lib.homelab-control." + NAME
HELPER = Path("/usr/lib/homelab-control") / NAME
SYSTEM = Path("/usr/lib/systemd/system")
MARKER = Path("/etc/homelab-control/mergerfs-apply.enabled")
FILES = {
    Path("/etc/apparmor.d") / PROFILE: "debian/apparmor/" + PROFILE,
    SYSTEM / DROP: "debian/" + DROP,
    SYSTEM / UNIT: "common/" + UNIT,
    SYSTEM / SOCKET: "common/" + SOCKET,
}


def require(ok, message):
    if not ok:
        raise RuntimeError(message)


def run(*args):
    return subprocess.check_output(args, text=True, timeout=10).rstrip("\n")


def prop(unit, key):
    return run("systemctl", "show", unit, "-p", key, "--value")


def binding(unit):
    require(prop(unit, "LoadState") == "loaded" and
            prop(unit, "NeedDaemonReload") == "no" and
            prop(unit, "FragmentPath") == str(SYSTEM / UNIT) and
            str(SYSTEM / DROP) in prop(unit, "DropInPaths").split(),
            "Inspect the loaded template, overrides and packaged AppArmor drop-in.")
    shown = prop(unit, "AppArmorProfile")
    if shown == NAME + " (ignore_errors=no)":
        return
    require(shown == NAME, "Check effective AppArmorProfile and ignore_errors.")
    # The D-Bus (bs) value exposes ignore_errors even when display text differs.
    bus = "org.freedesktop.systemd1"
    path = run("busctl", "call", bus, "/org/freedesktop/systemd1",
               bus + ".Manager", "LoadUnit", "s", unit)
    require(path.startswith('o "/org/freedesktop/systemd1/unit/') and path.endswith('"'),
            "Cannot resolve the effective unit.")
    value = run("busctl", "get-property", bus, path[3:-1], bus + ".Service", "AppArmorProfile")
    require(value == f'(bs) false "{NAME}"',
            "Check effective AppArmorProfile. Missing or ignored failures are unsafe.")


def check():
    version = run("dpkg-query", "-W", "-f=${Status} ${Version}", "homelab-control")
    require(version.startswith("install ok installed "), "Check homelab-control package status.")
    print(version)
    for path in [*FILES, HELPER]:
        require(run("dpkg-query", "-S", str(path)) == "homelab-control: " + str(path)
                and path.is_file() and not path.is_symlink(), f"Check package ownership of {path}")
        if path in FILES:
            require(path.read_bytes() == (ROOT / "packaging" / FILES[path]).read_bytes(),
                    f"Package drift at {path}. Compare with the reviewed build.")
    for line in run("dpkg", "--verify", "homelab-control").splitlines():
        require(line.split()[-1] not in {str(p) for p in [*FILES, HELPER]},
                "Package verification found helper or policy drift.")
    require(Path("/sys/module/apparmor/parameters/enabled").read_text().strip() == "Y",
            "AppArmor disabled. Enforcement unavailable.")
    lines = Path("/sys/kernel/security/apparmor/profiles").read_text().splitlines()
    require([s for s in lines if s.startswith(NAME + " ")] == [NAME + " (enforce)"],
            "Profile absent or not enforcing. Installation tolerates load failure. Inspect parser and journal.")
    binding(BASE + "@diagnostic.service")
    state = prop(SOCKET, "ActiveState")
    ready = (MARKER.is_file() and not MARKER.is_symlink() and state == "active"
             and prop(SOCKET, "SubState") == "listening")
    print(f"Profile enforcing, mandatory template binding. Marker present={MARKER.is_file()}, socket={state}.")
    print("Runtime save and loaded policy bytes remain unverified.")
    if not ready:
        print("Opt-in inactive or unavailable. Check the marker and socket separately.")
    return ready


if __name__ == "__main__":
    os.environ.clear()
    os.environ.update(PATH="/usr/sbin:/usr/bin", LC_ALL="C")
    try:
        sys.exit(0 if check() else 2)
    except (RuntimeError, OSError, subprocess.SubprocessError) as error:
        sys.exit(f"Unverified. Check package, systemd and securityfs read access. {error}")
