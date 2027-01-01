# SPDX-FileCopyrightText: 2026 The Homelab Control Authors
# SPDX-License-Identifier: GPL-3.0-or-later
"""Pure fixtures only. No real images, guests, keys or container tools."""
import hashlib
import io
import tarfile
from pathlib import Path
import struct
import subprocess
import tempfile
import unittest
from unittest.mock import patch

from dev.vm import collect_evidence as collector
from dev.vm import verify_disk as vm


def image(parent=b""):
    return struct.pack(">4sIQI", b"QFI\xfb", 3, 104 if parent else 0, len(parent)).ljust(104, b"\0") + parent


class DiskIdentity(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name).resolve()
        self.base = self.root / "hc-test-base-ubuntu-26.10.qcow2"
        self.overlay = self.root / "hc-test-x.qcow2"
        self.seed = self.root / "hc-test-x-seed.iso"
        self.seed.write_bytes(b"seed")
        self.base.write_bytes(image())
        self.overlay.write_bytes(image(bytes(self.base)))
        self.sums = self.root / "images/stonking/SHA256SUMS"
        self.sums.parent.mkdir(parents=True)
        self.sums.with_suffix(".gpg").write_bytes(b"fixture")
        self.sums.write_text(hashlib.sha256(image()).hexdigest() + " *ubuntu-26.10-server-cloudimg-amd64.img\n")
        self.blocks = f"Type Device Target Source\n-------\nfile disk vda {self.overlay}\nfile cdrom sda {self.seed}"
        (self.sums.parent / "ubuntu-26.10-server-cloudimg-amd64.img").write_bytes(image())
        self.xml = f"""<domain id="2"><name>hc-test-x</name>
          <description>Homelab Control disposable test VM (26.10). created-by=homelab-control/dev/vm/hc-vm.sh</description>
          <devices><disk device="disk" type="file"><target dev="vda"/><driver type="qcow2"/><source file="{self.overlay}"/>
          <backingStore type="file"><format type="qcow2"/><source file="{self.base}"/><backingStore/></backingStore>
          </disk><disk device="cdrom" type="file"><target dev="sda"/><readonly/><source file="{self.seed}"/></disk></devices></domain>"""

    def reply(self, args, **kw):
        if args[0] == "gpg":
            self.assertIn("--no-auto-key-retrieve", args)
            self.assertEqual(kw["input"], self.sums.read_bytes())
            return b"[GNUPG:] VALIDSIG PIN 0\n"
        self.assertEqual(args[:3], ["virsh", "--connect", "qemu:///system"])
        if args[3] == "pool-dumpxml":
            return f'<pool type="dir"><target><path>{self.root}</path></target></pool>'
        if args[3] == "vol-path":
            return str(self.root / args[-1])
        if args[3] == "domblklist":
            return self.blocks
        self.assertEqual(args[3:], ["dumpxml", "hc-test-x"])
        return self.xml

    def check_disk(self, mode="live", pin="PIN"):
        with patch.object(vm.subprocess, "check_output", self.reply):
            vm.verify(mode, "hc-test-x", "26.10", "stonking", "hc-test", self.root, pin)

    def test_valid(self):
        for mode in ("image", "base", "boot", "live"):
            self.check_disk(mode)

    def test_wrong_signer_and_ambiguous_manifest(self):
        with self.assertRaises(ValueError):
            self.check_disk(pin="OTHER")
        self.sums.write_bytes(self.sums.read_bytes() * 2)
        with self.assertRaises(ValueError):
            self.check_disk()

    def test_reject_missing_signature_and_wrong_release(self):
        with self.assertRaisesRegex(ValueError, "bad release"):
            vm.verify("boot", "hc-test-x", "26.04", "stonking", "hc-test", self.root, "PIN")
        self.sums.with_suffix(".gpg").unlink()
        with self.assertRaises(FileNotFoundError):
            self.check_disk()

    def test_preboot_and_staging_order(self):
        root = Path(__file__).resolve().parents[2] / "dev/vm"
        create = (root / "hc-vm.sh").read_text().split("create() {")[1]
        order = [create.index(x) for x in ("verify_disk image", "verify_disk base",
                 'v vol-create-as "$POOL" "$vol"', 'launch "$name"', 'wait_ssh "$name"')]
        self.assertEqual(order, sorted(order))
        driver = (root / "run-m1-validation.sh").read_text()
        self.assertLess(driver.index("verify-disk"), driver.index('"$vm" wait'))
        self.assertLess(driver.index("systemd-detect-virt"), driver.rindex("verify-disk"))
        self.assertLess(driver.rindex("verify-disk"), driver.index("sudo rm -rf /opt/hc"))

    def test_intent_is_distinct_from_live(self):
        uuid = "a" * 8 + "-1111-4111-8111-aaaaaaaaaaaa"
        xml = self.xml.replace('id="2"', 'type="kvm"').replace("<devices>", f"""<uuid>{uuid}</uuid>
            <devices><interface type="network"><source network="default"/></interface>""")
        xml = xml.replace('dev="vda"', 'dev="vda" bus="virtio"').replace("<readonly/>", '<driver type="raw"/><readonly/>')
        args = ("hc-test-x", "26.10", self.overlay, self.base, self.seed)
        vm.domain(*args, xml, uuid)
        plain = xml[:xml.index("<backingStore ")] + xml[xml.index("</backingStore>") + len("</backingStore>"):]
        vm.domain(*args, plain, uuid)
        for a, b in [(str(self.base), "/wrong"), (str(self.overlay), "/wrong"), ("sda", "vda"),
                     (str(self.seed), "/wrong"), ("default", "other"), (uuid, "other"),
                     ("<devices>", "<devices><disk/>"), ('type="kvm"', 'id="9"')]:
            with self.subTest(field=a), self.assertRaises(ValueError):
                vm.domain(*args, xml.replace(a, b), uuid)
        self.xml = plain.replace('type="kvm"', 'id="9"')
        with self.assertRaises(ValueError):
            self.check_disk()

    def test_launch_refusals(self):
        script = (Path(__file__).resolve().parents[2] / "dev/vm/hc-vm.sh").read_text()
        launch = script[script.index("retained() {"):script.index("create() {")]
        stub = """
CONN=test; POOL=test; MARK=test; NET=default
die(){ exit 40; }
verify_disk(){
  echo "$1"
  if [[ "$1" == intent ]]; then read -r data; [[ "$data" == planned ]] || exit 41; fi
  if [[ "$1" == "$fail" ]]; then return 42; fi
}
virt-install(){
  [[ "$*" == *"--print-xml --dry-run"* ]] || exit 43
  echo planned
}
v(){
  case "$1" in
    list)
      if [[ "$fail" == list ]]; then return 44; fi
      if [[ "$fail" == exists ]]; then echo hc-test-x; fi
      if [[ "$fail" == collision ]]; then echo "$uuid"; fi ;;
    define|create)
      [[ "$(cat "$2")" == planned && "$3" == --validate ]] || exit 45
      echo "$1"
      if [[ "$fail" == tamper ]]; then echo changed >"$2"; fi ;;
    domuuid) if [[ "$fail" == swapped ]]; then echo other; else echo "$uuid"; fi ;;
    *) exit 46 ;;
  esac
}
"""
        for fail in ("ok", "boot", "intent", "list", "exists", "collision", "swapped", "tamper", "live"):
            with self.subTest(fail=fail), tempfile.TemporaryDirectory() as tmp:
                r = subprocess.run(["/bin/bash", "-euc", stub + launch + '\nlaunch hc-test-x 26.10 x y\necho access'],
                                   env={"PATH": "/usr/bin:/bin", "TMPDIR": tmp, "fail": fail},
                                   text=True, capture_output=True)
                self.assertEqual(r.returncode == 0, fail == "ok", r)
                self.assertEqual("define" in r.stdout, fail in ("ok", "swapped", "tamper", "live"), r)
                self.assertEqual("create" in r.stdout, fail in ("ok", "live"), r)
                self.assertEqual("access" in r.stdout, fail == "ok")
                if fail != "ok":
                    self.assertIn("diagnose hc-test-x", r.stderr)
                else:
                    self.assertEqual(r.stdout.splitlines(), ["boot", "intent", "define", "create", "live", "access"])

    def test_failed_collection(self):
        root = Path(__file__).resolve().parents[2]
        driver = (root / "dev/vm/run-m1-validation.sh").read_text()
        tail = driver[driver.index("# Only host-generated"):]
        stub = """
tmp=$(mktemp -d); out=$PWD/results; rel=26.10; name=hc-test-x; vm=fake
echo identity > "$tmp/disk-evidence"
fake(){
  if [[ "$*" == *guest-validate* ]]; then echo PRIVATE; return "$guest"; fi
  if [[ "$failure" == transfer ]]; then return 42; fi
  tar -cf - out
}
virsh(){ if [[ "$2" == version ]]; then echo test; else echo '<name>test</name>'; fi; }
virt-install(){ echo stub; }
qemu-system-x86_64(){ echo stub; }
"""
        cases = (("transfer", 37), ("transfer", 0), ("link", 39), ("ok", 0), ("ok", 11),
                 ("console", 0), ("console", 31), ("archive", 0), ("archive", 32), ("payload", 33))
        collisions = {f"{name}/{kind}": (name, kind)
                      for name in ("guest-console.log", "host-environment.txt")
                      for kind in ("file", "directory")}
        for failure, guest in (*cases, *((key, 0) for key in collisions)):
            with self.subTest(failure=failure, guest=guest), tempfile.TemporaryDirectory() as tmp:
                directory = Path(tmp)
                # Reduce only the private fixture's caps. No runtime overrides.
                harness = root
                if failure in ("console", "archive", "payload"):
                    harness = directory
                    script = harness / "dev/vm/collect_evidence.py"
                    script.parent.mkdir(parents=True)
                    cap = {"console": 7, "archive": 10239, "payload": 6}[failure]
                    source = Path(collector.__file__).read_text()
                    script.write_text(source.replace('if __name__ == "__main__":',
                                                     f'{failure.upper()} = {cap}\nif __name__ == "__main__":'))
                evidence = directory / "out"
                evidence.mkdir()
                (evidence / "SUMMARY.txt").write_text("fixture")
                if failure in collisions:
                    name, kind = collisions[failure]
                    planted = evidence / name
                    if kind == "directory":
                        planted.mkdir()
                        planted /= "planted"
                    planted.write_text("guest data")
                if failure == "link":
                    (evidence / "unsafe").symlink_to("../other")
                r = subprocess.run(["/bin/bash", "-euo", "pipefail", "-c", stub + tail], cwd=tmp,
                                   env={"PATH": "/usr/bin:/bin", "root": str(harness), "TMPDIR": tmp,
                                        "guest": str(guest), "failure": failure}, text=True, capture_output=True)
                expected = {"transfer": 42, "ok": 0}.get(failure, 1)
                self.assertEqual(r.returncode, guest or expected, r)
                self.assertFalse(list(directory.glob("tmp.*")))
                if failure == "ok":
                    console = directory / "results/guest-console.log"
                    metadata = directory / "results/host-environment.txt"
                    for path in (console, metadata):
                        self.assertTrue(path.is_file() and not path.is_symlink())
                    self.assertEqual(console.read_bytes(), b"PRIVATE\n")
                    self.assertIn(f"guest_validate_exit={guest}", metadata.read_text().splitlines())
                if failure in ("console", "archive", "payload"):
                    self.assertIn("exceeds", r.stderr)
                self.assertEqual((directory / "results").exists(), failure == "ok", r)
                self.assertFalse(list(directory.glob(".collect.*")))
                if failure != "ok":
                    status, = directory.glob("hc-vm-failure.*/status.txt")
                    self.assertEqual(status.stat().st_mode & 0o777, 0o600)
                    self.assertEqual(status.parent.stat().st_mode & 0o777, 0o700)
                    self.assertIn(f"guest_exit={guest}", status.read_text())
                    self.assertNotIn("PRIVATE", status.read_text())
                    if failure in collisions:
                        self.assertIn("phase=extract ", status.read_text())
                        self.assertNotIn("guest data", status.read_text())

    def test_wrong_block_list(self):
        self.blocks += "\nblock disk vdb /unexpected"
        with self.assertRaisesRegex(ValueError, "block list"):
            self.check_disk()

    def test_modified_pool_bytes(self):
        self.base.write_bytes(image() + b"extra")
        for mode in ("base", "boot", "live"):
            with self.assertRaisesRegex(ValueError, "signed image"):
                self.check_disk(mode)

    def test_link_or_wrong_header(self):
        self.overlay.write_bytes(image(b"x" * len(bytes(self.base))))
        with self.assertRaisesRegex(ValueError, "overlay parent"):
            self.check_disk("boot")
        self.overlay.unlink()
        self.overlay.symlink_to(self.base)
        with self.assertRaisesRegex(ValueError, "regular file"):
            self.check_disk()

    def test_bad_domain_never_opens_disks(self):
        good = self.xml
        for old, new in [(str(self.overlay), "/unexpected"), (str(self.base), "/other"),
                         (str(self.seed), "/unknown"), ('id="2"', ''), ("<devices>", "<devices><disk/>"),
                         ("<backingStore/>", "<backingStore><source/></backingStore>"),
                         ("<driver", "<source/><driver"), ("<driver", "<dataStore/><driver")]:
            self.xml = good.replace(old, new)
            with self.subTest(new=new), patch.object(vm, "regular", wraps=vm.regular) as opened:
                with self.assertRaises(ValueError):
                    self.check_disk()
                self.assertEqual(opened.call_count, 2)  # manifest and detached signature only


class EvidenceLimits(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.base = Path(tmp.name)
        self.archive = self.base / "guest.tar"
        self.dest = self.base / "stage"

    def fixture(self, sizes):
        with tarfile.open(self.archive, "w") as tar:
            for i, size in enumerate(sizes):
                entry = tarfile.TarInfo(f"out/{i}" if i else "out/SUMMARY.txt")
                entry.size = size
                tar.addfile(entry, io.BytesIO(b"x" * size))

    def test_stream_boundary(self):
        with patch.object(collector, "CHUNK", 3):
            for console in (False, True):
                path = self.base / str(console)
                output = io.BytesIO() if console else None
                collector.receive(io.BytesIO(b"12345"), path, 5, output)
                self.assertEqual(path.read_bytes(), b"12345")
                if console:
                    self.assertEqual(output.getvalue(), b"12345")
                over = path.with_suffix(".over")
                with self.assertRaisesRegex(ValueError, "stream exceeds"):
                    collector.receive(io.BytesIO(b"123456"), over, 5, output)
                self.assertLessEqual(over.stat().st_size, 5)

    def test_preflight_limits(self):
        with patch.multiple(collector, ENTRIES=32, PAYLOAD=32):
            for sizes in ([0] * 33, [1] * 31 + [2], [33]):
                self.fixture(sizes)
                with self.assertRaisesRegex(ValueError, "extraction limits"):
                    collector.collect(self.archive, self.dest)
                self.assertFalse(self.dest.exists())
            self.fixture([1] * 32)
            collector.collect(self.archive, self.dest)
            self.assertEqual(len(list(self.dest.iterdir())), 32)

    def test_reserved_names_refused_before_extraction(self):
        for name in ("guest-console.log", "host-environment.txt"):
            for kind in ("file", "directory", "implicit", "link"):
                with self.subTest(name=name, kind=kind):
                    with tarfile.open(self.archive, "w") as tar:
                        tar.addfile(tarfile.TarInfo("out/SUMMARY.txt"))
                        entry = tarfile.TarInfo(f"out/{name}")
                        if kind == "directory":
                            entry.type = tarfile.DIRTYPE
                        if kind == "link":
                            entry.type = tarfile.SYMTYPE
                            entry.linkname = "SUMMARY.txt"
                        if kind != "implicit":
                            tar.addfile(entry)
                        if kind in ("directory", "implicit"):
                            tar.addfile(tarfile.TarInfo(f"out/{name}/planted"))
                    with self.assertRaisesRegex(ValueError, "reserved host"):
                        collector.collect(self.archive, self.dest)
                    self.assertFalse(self.dest.exists())

    def test_bad_or_short_archive(self):
        self.fixture([3])
        raw = self.archive.read_bytes()
        for data in (b"", raw[:-1], raw[:512], raw[:1536], raw[:1024] + b"!" + raw[1025:]):
            self.archive.write_bytes(data)
            with self.assertRaises((ValueError, tarfile.TarError)):
                collector.collect(self.archive, self.dest)
            self.assertFalse(self.dest.exists())

    def test_space_on_each_filesystem(self):
        self.fixture([3])
        stage = self.base / "separate"
        stage.mkdir()
        with patch.object(collector.shutil, "disk_usage") as usage:
            usage.return_value.free = collector.RESERVE + 4
            with self.assertRaisesRegex(OSError, "space"):
                collector.receive(io.BytesIO(b"x"), self.dest, 5)
            usage.assert_called_once_with(self.base)
            self.assertFalse(self.dest.exists())
            usage.return_value.free = collector.RESERVE + 3 + collector.CONSOLE - 1
            with self.assertRaisesRegex(OSError, "space"):
                collector.collect(self.archive, stage / "out")
            usage.assert_called_with(stage)
            self.assertFalse((stage / "out").exists())


class Upgrade(unittest.TestCase):
    def test_refresh_before_install(self):
        path = Path(__file__).resolve().parents[2] / "dev/disposable/systemd-container.sh"
        script = path.read_text().split('# The upgrade test must start', 1)[1].split('\n', 1)[1].split('env_args=()')[0]
        stub = """name=test; root=test
docker() {
  echo "$@"
  if [[ "$*" == *apt-get* ]]; then return "$result"; fi
}
"""
        for result in (0, 42):
            run = subprocess.run(["/bin/bash", "-euc", stub + script, "stub", "--upgrade", str(path)],
                                 env={"PATH": "/missing", "result": str(result)}, text=True, capture_output=True)
            self.assertIn("apt-get update --error-on=any", run.stdout)
            self.assertEqual(run.returncode, result)
            self.assertEqual("exec test /opt/hc/tests/packaging/upgrade-test.sh" in run.stdout, not result)
