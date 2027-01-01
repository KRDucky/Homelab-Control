# SPDX-FileCopyrightText: 2027 The Homelab Control Authors
# SPDX-License-Identifier: GPL-3.0-or-later

"""Static package contract. Kernel enforcement needs an installed guest."""

from pathlib import Path
import unittest


PROFILE = (Path(__file__).resolve().parents[2] / "packaging/debian/apparmor"
           / "usr.lib.homelab-control.hc-mergerfs-apply")


class MergerfsProfileTest(unittest.TestCase):
    def setUp(self):
        self.rules = {line.partition("#")[0].strip()
                      for line in PROFILE.read_text(encoding="utf-8").splitlines()}

    def test_save_and_recovery_paths(self):
        # Exclusive flock on the parent requested w as well as the lock
        # permission on Debian 13. Only the directory itself needs rwk.
        # Write still needs the fixed temporary names on older helpers.
        expected = {"/etc/ rwk,", "/etc/fuse.conf r,"}
        for name in ("fstab", "snapraid.conf"):
            for backup in ("", ".hc-mergerfs-bak"):
                for temp in ("", ".hc-tmp"):
                    expected.add(f"/etc/{name}{backup}{temp} rwl,")
        # Include qualified and quoted paths so an extra descendant grant
        # cannot hide behind a file or owner prefix.
        self.assertEqual({r for r in self.rules if "/etc" in r
                          and not r.startswith(("deny ", "@{HC_SAVE_TMP} ="))}, expected)

    def test_inherited_executables(self):
        # These programs inherit the same directory permission via ix.
        self.assertEqual({r for r in self.rules if "ix," in r}, {
            "/usr/bin/mergerfs ix,", "/usr/bin/snapraid ix,",
            "/usr/bin/systemd-run ix,", "/usr/lib/systemd/systemd-run ix,",
            "/lib/systemd/systemd-run ix,",
        })

    def test_exclusive_creates(self):
        # Pin the entire prefix and suffix grammar. A trailing '*' would
        # also admit .fstab.hc-1.old and .snapraid.conf.hc-1-unmanaged.
        expected = {"@{HC_SAVE_TMP} = /etc/.{fstab,snapraid.conf}{,.hc-mergerfs-bak}.hc-",
                    "@{HC_SAVE_TMP}[0-9] rw,"}
        for digits in range(2, 11):
            expected.add("@{HC_SAVE_TMP}[1-9]" + "[0-9]" * (digits - 1) + " rw,")
        self.assertEqual({r for r in self.rules if "HC_SAVE_TMP" in r}, expected)

    def test_confinement(self):
        expected = {f"capability {cap}," for cap in
                    ("sys_admin", "dac_override", "dac_read_search", "fowner", "chown")}
        expected.update(f"deny network {family}," for family in
                        ("inet", "inet6", "netlink", "packet", "bluetooth", "vsock"))
        expected.update({"deny ptrace,", "deny pivot_root,",
                         "deny /etc/homelab-control/** rwklmx,",
                         "deny /var/lib/homelab-control/** rwklmx,",
                         "deny /var/log/homelab-control{,-broker}/** rwklmx,"})
        self.assertEqual({r for r in self.rules if r.startswith(
            ("capability", "deny ", "network", "file ", "file,", "/**"))}, expected)
