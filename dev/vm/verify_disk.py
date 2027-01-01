# SPDX-FileCopyrightText: 2026 The Homelab Control Authors
# SPDX-License-Identifier: GPL-3.0-or-later
"""Read-only checks for the harness's directory pool. Never follow an image-supplied path."""
import hashlib
import os
from pathlib import Path
import re
import stat
import struct
import subprocess
import sys
import xml.etree.ElementTree as ET


def require(ok, message):
    if not ok:
        raise ValueError(message)


def virsh(*args):
    return subprocess.check_output(["virsh", "--connect", "qemu:///system", *args], text=True).strip()


def one(node, path):
    item, = node.findall(path)
    return item


def regular(path):
    # Resolve each component without following links. Inspect type before opening for I/O.
    fd = os.open("/", os.O_PATH)
    try:
        for part in path.parts[1:]:
            require(part != "..", "invalid path")
            child = os.open(part, os.O_PATH | os.O_NOFOLLOW, dir_fd=fd)
            os.close(fd)
            fd = child
        info = os.fstat(fd)
        require(stat.S_ISREG(info.st_mode) and info.st_nlink == 1, "expected single regular file")
        return open(f"/proc/self/fd/{fd}", "rb")
    finally:
        os.close(fd)


def signed_digest(state, release, code, key):
    directory = state / "images" / code
    with regular(directory / "SHA256SUMS") as f:
        data = f.read()
    with regular(directory / "SHA256SUMS.gpg") as sig:
        status = subprocess.check_output(
            ["gpg", "--no-options", "--homedir", str(state / "gnupg"), "--batch",
             "--no-auto-key-retrieve", "--status-fd", "1", "--verify", f"/proc/self/fd/{sig.fileno()}", "-"],
            input=data, pass_fds=(sig.fileno(),)).decode()
    valid = [line.split()[2] for line in status.splitlines() if line.startswith("[GNUPG:] VALIDSIG ")]
    require(valid == [key], "missing or ambiguous Ubuntu signature")
    image = f"ubuntu-{release}-server-cloudimg-amd64.img"
    row, = [line for line in data.decode().splitlines() if line.split() and line.split()[-1].lstrip("*") == image]
    require(re.fullmatch(r"[a-f0-9]{64} [ *]" + re.escape(image), row), "invalid release checksum")
    print(f"image={image} signer={key} manifest_sha256={hashlib.sha256(data).hexdigest()}")
    return row[:64]


def header(f, backing=None):
    # Read just the qcow2 header. No opening the chain, external data file or lock overrides.
    magic, version, offset, size = struct.unpack(">4sIQI", f.read(20))
    require(magic == b"QFI\xfb" and version in (2, 3), "expected qcow2")
    if version == 3:
        f.seek(72)
        features, = struct.unpack(">Q", f.read(8))
        require(not features & 4, "external data file")
    if backing is None:
        require(offset == size == 0, "base has a parent")
    else:
        expected = os.fsencode(backing)
        require(72 <= offset <= 2**21 and size == len(expected), "invalid backing field")
        f.seek(offset)
        require(f.read(size) == expected, "wrong overlay parent")


def source(node, expected):
    src = one(node, "source")
    require(node.get("type") == "file" and src.get("file") == str(expected)
            and set(src.attrib) <= {"file", "index"} and all(c.tag == "seclabel" for c in src),
            "unexpected disk source")


def domain(name, release, overlay, base, seed, intent=None, uuid=None):
    xml = ET.fromstring(virsh("dumpxml", name) if intent is None else intent)
    require(xml.tag == "domain" and one(xml, "name").text == name, "unexpected domain")
    if uuid is not None:
        require(one(xml, "uuid").text == uuid, "unexpected domain UUID")
    if intent is None:
        require(xml.get("id", "").isdigit(), "expected live domain")
    else:
        require("id" not in xml.attrib and xml.get("type") == "kvm", "expected inactive KVM definition")
        require(not any("}" in node.tag for node in xml.iter()), "unexpected XML extensions")
        interface = one(one(xml, "devices"), "interface")
        require(interface.get("type") == "network" and one(interface, "source").get("network") == "default",
                "unexpected guest network")
    require(one(xml, "description").text == f"Homelab Control disposable test VM ({release}). "
            "created-by=homelab-control/dev/vm/hc-vm.sh", "wrong domain marker")
    devices = one(xml, "devices")
    require(len(devices.findall("disk")) == 2 and not any(devices.findall(t) for t in
            ("filesystem", "hostdev", "redirdev")) and not xml.findall(".//dataStore"), "unexpected devices")
    disk = one(devices, "disk[@device='disk']")
    cd = one(devices, "disk[@device='cdrom']")
    if intent is None:
        # Require the live block list to agree with XML. Reject unknown or duplicate devices.
        rows = virsh("domblklist", name, "--details").splitlines()
        require(len(rows) >= 4 and set(rows[1].strip()) == {"-"}, "ambiguous block list")
        expected = []
        for node, path in ((disk, overlay), (cd, seed)):
            expected.append(["file", node.get("device"), one(node, "target").attrib["dev"], str(path)])
        require(sorted(row.split(None, 3) for row in rows[2:]) == sorted(expected), "wrong block list")
    else:
        require(one(disk, "target").get("dev") == "vda" and one(disk, "target").get("bus") == "virtio"
                and one(cd, "target").get("dev") == "sda" and one(cd, "driver").get("type") == "raw",
                "unexpected planned disk mapping")
        require(not disk.findall("readonly") and not xml.findall(".//mirror"), "unexpected storage options")
    source(cd, seed)
    one(cd, "readonly")
    require(all(not len(b) and not b.attrib for b in cd.findall("backingStore"))
            and len(cd.findall("backingStore")) <= 1, "unexpected seed backing")
    source(disk, overlay)
    require(one(disk, "driver").get("type") == "qcow2", "wrong overlay format")
    # Inactive XML may omit the chain. The overlay header and signed base are
    # checked independently before launch. Live XML must always expose the chain.
    if intent is not None and not disk.findall("backingStore"):
        return
    parent = one(disk, "backingStore")
    source(parent, base)
    require(one(parent, "format").get("type") == "qcow2" and
            len(one(parent, "backingStore")) == 0 and not one(parent, "backingStore").attrib, "unexpected backing chain")


def verify(mode, name, release, code, pool, state, key, uuid=None):
    require(mode in ("image", "base", "boot", "intent", "live") and re.fullmatch(r"hc-test-[a-z0-9][a-z0-9-]{0,40}", name),
            "bad selector")
    require({"26.10": "stonking", "26.04": "resolute", "22.04": "jammy"}.get(release) == code,
            "bad release")
    digest = signed_digest(Path(state).absolute(), release, code, key)
    if mode == "image":
        check_base(Path(state).absolute() / "images" / code / f"ubuntu-{release}-server-cloudimg-amd64.img", digest)
        return
    xml = ET.fromstring(virsh("pool-dumpxml", pool))
    root = Path(one(xml, "target/path").text)
    require(xml.tag == "pool" and xml.get("type") == "dir" and root.is_absolute() and root != Path("/")
            and ".." not in root.parts, "not a local directory pool")

    def volume(filename):
        expected = root / filename
        require(virsh("vol-path", "--pool", pool, filename) == str(expected), "unexpected volume")
        return expected

    base = volume(f"hc-test-base-ubuntu-{release}.qcow2")
    if mode != "base":
        overlay = volume(name + ".qcow2")
        seed = volume(name + "-seed.iso")
        if mode == "intent":
            require(uuid and re.fullmatch(r"[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}", uuid), "bad UUID")
            domain(name, release, overlay, base, seed, sys.stdin.buffer.read(), uuid)
        elif mode == "live":
            domain(name, release, overlay, base, seed, uuid=uuid)
        with regular(seed), regular(overlay) as disk:
            header(disk, base)
        print(f"domain={name} overlay={overlay} seed={seed}")
    check_base(base, digest)
    print(f"pool={pool} base={base} sha256={digest} phase={mode}")


def check_base(base, digest):
    with regular(base) as f:
        header(f)
        f.seek(0)
        h = hashlib.sha256()
        for block in iter(lambda: f.read(1024 * 1024), b""):
            h.update(block)
        require(h.hexdigest() == digest, "pool base differs from signed image")


if __name__ == "__main__":
    verify(*sys.argv[1:])
