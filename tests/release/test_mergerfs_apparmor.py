# SPDX-FileCopyrightText: 2027 The Homelab Control Authors
# SPDX-License-Identifier: GPL-3.0-or-later
"""Offline only. No service, kernel, package manager or guest access."""
import contextlib
import io
import json
from pathlib import Path
import runpy
import subprocess
import tempfile
import unittest
from unittest.mock import MagicMock, patch

ROOT = Path(__file__).resolve().parents[2]
FIX = ROOT / "tests/vm-fixtures/mergerfs-apparmor"
D = runpy.run_path(str(FIX / "installed.py"))
G = runpy.run_path(str(FIX / "guest.py"))


class Diagnostic(unittest.TestCase):
    def setUp(self):
        self.props = dict(AppArmorProfile=D["NAME"], LoadState="loaded", NeedDaemonReload="no",
                          FragmentPath=str(D["SYSTEM"] / D["UNIT"]),
                          DropInPaths=str(D["SYSTEM"] / D["DROP"]), ActiveState="active", SubState="listening")
        self.binding = '(bs) false "hc-mergerfs-apply"'
        self.enabled = "Y"
        self.profiles = G["LABEL"]
        self.drift = None
        self.owner = "homelab-control"
        self.verify = ""
        self.marker = True

    def command(self, *args):
        if args[:2] == ("dpkg-query", "-W"):
            return "install ok installed 1"
        if args[:2] == ("dpkg-query", "-S"):
            return self.owner + ": " + args[2]
        if args[:2] == ("dpkg", "--verify"):
            return self.verify
        if args[:2] == ("systemctl", "show"):
            return self.props[args[4]]
        if args[:2] == ("busctl", "call"):
            return 'o "/org/freedesktop/systemd1/unit/fixture"'
        self.assertEqual(args, ("busctl", "get-property", "org.freedesktop.systemd1",
                                "/org/freedesktop/systemd1/unit/fixture",
                                "org.freedesktop.systemd1.Service", "AppArmorProfile"))
        return self.binding

    def check(self):
        contents = {p: (ROOT / "packaging" / src).read_bytes() for p, src in D["FILES"].items()}
        read = Path.read_bytes

        def data(path):
            if path == self.drift:
                return b"changed"
            if path in contents:
                return contents[path]
            self.assertTrue(path.is_relative_to(ROOT))
            return read(path)

        def kernel(path):
            if path.name == "enabled":
                return self.enabled
            self.assertEqual(path.name, "profiles")
            if self.profiles is None:
                raise PermissionError
            return self.profiles

        with (patch.dict(D["check"].__globals__, run=self.command),
              patch.object(Path, "read_bytes", data), patch.object(Path, "read_text", kernel),
              patch.object(Path, "is_symlink", return_value=False),
              patch.object(Path, "is_file", lambda p: p != D["MARKER"] or self.marker),
              contextlib.redirect_stdout(io.StringIO())):
            return D["check"]()

    def test_enforcing(self):
        self.assertTrue(self.check())

    def test_systemctl_rendering(self):
        self.props["AppArmorProfile"] = "hc-mergerfs-apply (ignore_errors=no)"
        self.assertTrue(self.check())
        for value in ("hc-mergerfs-apply (ignore_errors=yes)", "-hc-mergerfs-apply", ""):
            self.props["AppArmorProfile"] = value
            with self.assertRaisesRegex(RuntimeError, "effective"):
                self.check()

    def test_no_opt_in(self):
        self.marker = False
        self.assertFalse(self.check())
        self.marker = True
        self.props["ActiveState"] = "inactive"
        self.assertFalse(self.check())

    def test_optional_or_unknown_binding(self):
        for self.binding in ('(bs) true "hc-mergerfs-apply"', '(bs) false "-hc-mergerfs-apply"',
                             '(bs) false "other"', "", "hc-mergerfs-apply"):
            with self.subTest(binding=self.binding), self.assertRaisesRegex(RuntimeError, "effective"):
                self.check()

    def test_overrides(self):
        for key, value in (("DropInPaths", "/tmp/apparmor.conf"), ("NeedDaemonReload", "yes"),
                           ("FragmentPath", "/tmp/unit"), ("LoadState", "masked")):
            with patch.dict(self.props, {key: value}), self.assertRaisesRegex(RuntimeError, "template"):
                self.check()

    def test_package_drift(self):
        for self.drift in D["FILES"]:
            with self.assertRaisesRegex(RuntimeError, "drift"):
                self.check()
        self.drift = None
        self.verify = "??5??????    " + str(D["HELPER"])
        with self.assertRaisesRegex(RuntimeError, "drift"):
            self.check()
        self.owner = "other"
        with self.assertRaisesRegex(RuntimeError, "ownership"):
            self.check()

    def test_install_success_without_enforcement(self):
        for self.profiles in ("", "hc-mergerfs-apply (complain)", "other (enforce)",
                              G["LABEL"] + "\nhc-mergerfs-apply (complain)"):
            with self.assertRaisesRegex(RuntimeError, "load failure"):
                self.check()
        self.profiles = None
        with self.assertRaises(PermissionError):
            self.check()
        self.enabled = "N"
        with self.assertRaisesRegex(RuntimeError, "disabled"):
            self.check()

    def test_explicit_mode_only(self):
        for args in ([], ["--repair"], ["--offline", "--installed"]):
            result = subprocess.run([ROOT / "tests/packaging/mergerfs-apparmor-check.sh", *args],
                                    capture_output=True)
            self.assertEqual(result.returncode, 2)


class Evidence(unittest.TestCase):
    def test_identity(self):
        nonce = "04b095e9-e046-4eb8-bbfd-0b3e29caea48"
        tag = "hc086-disposable-" + nonce
        cmd = "hc086=" + nonce
        mount = "5 1 0:7 / /etc rw - tmpfs " + tag + " rw"
        G["identity"](tag, cmd, mount, nonce)
        for serial, line, tree in (("other", cmd, mount), (tag, "", mount),
                                   (tag, cmd, mount.replace("tmpfs", "ext4")),
                                   (tag, cmd, mount.replace("/etc", "/etc/sub")),
                                   (tag, cmd, mount + "\n" + mount.replace("/etc", "/alias")),
                                   (tag, cmd, mount + "\n6 1 0:8 / /etc/fstab rw - tmpfs x rw")):
            with self.assertRaises(RuntimeError):
                G["identity"](serial, line, tree, nonce)

    def test_dac_or_unrelated_denial_is_insufficient(self):
        record = ('apparmor="DENIED" operation="open" profile="hc-mergerfs-apply" '
                  'name="/etc/.fstab.hc-1.old" pid=501 denied_mask="w"')
        self.assertTrue(G["denial_record"](record, 501))
        for field in record.split():
            self.assertFalse(G["denial_record"](record.replace(field, ""), 501))
        self.assertFalse(G["denial_record"](record, 50))

    def test_rollback_evidence(self):
        with tempfile.TemporaryDirectory() as tmp, contextlib.redirect_stdout(io.StringIO()):
            files = {name: Path(tmp) / name for name in ("F", "S", "FB", "SB")}
            result = dict(action="persist", outcome="failed", operation_id="fixture",
                          message=G["CHANGED"])
            with patch.dict(G["outcome"].__globals__, files):
                for name, data in (("F", G["OLD"]), ("S", G["HEADER"] + G["EDIT"]),
                                   ("FB", G["OLD"])):
                    files[name].write_bytes(data)
                    files[name].chmod(0o640 if name == "F" else 0o600)
                G["outcome"](result, "undo")
                result["message"] += G["RETAINED"]
                with self.assertRaises(RuntimeError):
                    G["outcome"](result, "external")
                files["F"].write_bytes(G["TABLE"] + G["EDIT"])
                G["outcome"](result, "external")
                files["FB"].chmod(0o644)
                with self.assertRaises(RuntimeError):
                    G["outcome"](result, "external")
                files["FB"].chmod(0o600)
                files["FB"].write_bytes(b"wrong")
                with self.assertRaises(RuntimeError):
                    G["outcome"](result, "external")
                result.update(outcome="succeeded", message="array definition written")
                for name, data in (("FB", G["OLD"]), ("F", G["TABLE"]), ("S", G["CONF"])):
                    files[name].write_bytes(data)
                with self.assertRaises(FileNotFoundError):
                    G["outcome"](result, "healthy")
                files["SB"].write_bytes(G["HEADER"])
                files["SB"].chmod(0o600)
                G["outcome"](result, "healthy")
                result["outcome"] = "uncertain"
                with self.assertRaises(RuntimeError):
                    G["outcome"](result, "healthy")


class Contention(unittest.TestCase):
    result = dict(operation_id="synthetic", outcome="failed", action="persist", exit_code=0,
                  message="array definition was not written")
    record = ('SYSCALL arch=c000003e syscall=73 success=no exit=-11 a0=c a1=6 pid=42 '
              'exe="/usr/lib/homelab-control/hc-mergerfs-apply"')

    def journal(self, message, ticks=range(101)):
        return "\n".join(json.dumps(dict(__MONOTONIC_TIMESTAMP=str(100000000 + t * 100000),
                                         MESSAGE=message)) for t in ticks)

    def test_timeout_and_false_positives(self):
        logs = self.journal(self.record)
        check = G["contention"]
        with contextlib.redirect_stdout(io.StringIO()):
            check(self.result, 100, 110.1, 42, 12, logs)
        for changes in (dict(message="failed"), dict(outcome="uncertain"), dict(action="mount"),
                        dict(exit_code=1), dict(exit_code=False), dict(operation_id=""),
                        dict(outcome="succeeded", message="array definition written")):
            with self.subTest(changes=changes), self.assertRaises(RuntimeError):
                check(dict(self.result, **changes), 100, 110.1, 42, 12, logs)
        for finish in (109.99, 115, 121):
            with self.assertRaises(RuntimeError):
                check(self.result, 100, finish, 42, 12, logs)
        for bad in ("", self.journal(self.record, [0, 100]), self.journal(self.record, range(80)),
                    logs.replace("exit=-11", "exit=-13"), logs.replace("pid=42", "pid=420"),
                    logs.replace("a0=c", "a0=3"), logs.replace("a1=6", "a1=2"),
                    logs.replace("syscall=73", "syscall=1"), logs.replace("hc-mergerfs", "other"),
                    logs.replace("success=no", "success=yes")):
            with self.assertRaises(RuntimeError):
                check(self.result, 100, 110.1, 42, 12, bad)

    def test_held_targets(self):
        with tempfile.TemporaryDirectory() as tmp, contextlib.redirect_stdout(io.StringIO()):
            root = Path(tmp)
            files = {name: root / name for name in ("F", "S", "FB", "SB")}
            with patch.dict(G["unchanged"].__globals__, ETC=root, **files):
                for key, data, mode in (("F", G["OLD"], 0o640), ("S", G["HEADER"], 0o600)):
                    files[key].write_bytes(data)
                    files[key].chmod(mode)
                original = G["unchanged"]()
                for path in (files["FB"], files["SB"], root / ".fstab.hc-5"):
                    path.touch()
                    with self.assertRaises(RuntimeError):
                        G["unchanged"]()
                    path.unlink()
                new = root / "replacement"
                new.write_bytes(G["OLD"])
                new.chmod(0o640)
                new.replace(files["F"])
                self.assertNotEqual(original, G["unchanged"]())
                files["S"].write_bytes(b"changed")
                with self.assertRaises(RuntimeError):
                    G["unchanged"]()

    def test_backed_loop(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            loop = root / "loop0"
            loop.mkdir()
            (loop / "size").write_text("0\n")
            G["diskless"](root)
            (loop / "size").write_text("2048\n")
            with self.assertRaises(RuntimeError):
                G["diskless"](root)
            (loop / "size").write_text("0\n")
            (loop / "loop").mkdir()
            (loop / "loop/backing_file").write_text("fixture")
            with self.assertRaises(RuntimeError):
                G["diskless"](root)

    def test_operator_evidence(self):
        proof = dict(nonce="vm", deb_sha256="package", inventory_sha256="a" * 64,
                     no_shares=True, no_persistence=True, no_passthrough=True)
        with contextlib.redirect_stdout(io.StringIO()):
            G["isolation"]("vm", "package", proof)
        for field in proof:
            for value in ("", "other", 1) if field.startswith("no_") else ("other",):
                with self.assertRaises(RuntimeError):
                    G["isolation"]("vm", "package", dict(proof, **{field: value}))

    def test_apply_finishes_under_lock(self):
        events = []
        plan = dict(action="persist", risk="disruptive", step_up_required=True, argv=[], token="one")
        pool = MagicMock()
        future = pool.return_value.__enter__.return_value.submit.return_value
        future.result.side_effect = lambda: events.append("response") or self.result
        clock = MagicMock()
        clock.monotonic.side_effect = [100, 110.1]
        system = MagicMock()
        system.close.side_effect = lambda _: events.append("close")
        locks = MagicMock()
        locks.LOCK_EX, locks.LOCK_NB = 2, 4
        locks.flock.side_effect = lambda _, op: events.append(op)
        post = MagicMock(return_value=plan)
        with (patch.object(G["concurrent"].futures, "ThreadPoolExecutor", pool),
              patch.dict(G["save"].__globals__, post=post, os=system, time=clock, fcntl=locks,
                         observe_helper=lambda _: (42, 12), run=lambda *_: self.journal(self.record),
                         unchanged=lambda: events.append("unchanged")),
              contextlib.redirect_stdout(io.StringIO())):
            self.assertEqual(G["save"]({}, "contended"), "synthetic")
        post.assert_called_once_with("plan", {}, G["REQUEST"])
        pool.return_value.__enter__.return_value.submit.assert_called_once_with(
            post, "apply", {}, dict(G["REQUEST"], token="one"))
        self.assertEqual(events, [6, "unchanged", "unchanged", "response", "unchanged", "close"])
