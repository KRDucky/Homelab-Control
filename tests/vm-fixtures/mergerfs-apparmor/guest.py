#!/usr/bin/python3 -IB
# SPDX-FileCopyrightText: 2027 The Homelab Control Authors
# SPDX-License-Identifier: GPL-3.0-or-later
"""Only for a separately authorized, purpose-built disposable VM."""
import concurrent.futures
import ctypes
import fcntl
import hashlib
import http.client
import json
import os
from pathlib import Path
import re
import runpy
import select
import struct
import subprocess
import sys
import tarfile
import time
import uuid

diag = runpy.run_path(str(Path(__file__).with_name("installed.py")))
run, require = diag["run"], diag["require"]
ETC = Path("/etc")
F, S, NEG = ETC / "fstab", ETC / "snapraid.conf", ETC / ".fstab.hc-1.old"
FB, SB = (Path(str(p) + ".hc-mergerfs-bak") for p in (F, S))
LABEL = "hc-mergerfs-apply (enforce)"
OLD = b"# synthetic fixture\n"
HEADER = (b"# Written by Homelab Control (MergerFS array definition). "
          b"Saving the array definition again replaces this file.\n")
TABLE = OLD + b"/mnt/disk1:/mnt/disk2 /mnt/pool fuse.mergerfs category.create=epmfs,allow_other 0 0\n"
CONF = (HEADER + b"parity /mnt/parity1/snapraid.parity\ncontent /var/snapraid/content\n"
        b"content /mnt/disk1/snapraid.content\ndata d1 /mnt/disk1\ndata d2 /mnt/disk2\n")
REQUEST = dict(action="persist", branches=["/mnt/disk1", "/mnt/disk2"],
               mountpoint="/mnt/pool", policy="epmfs", parity=["/mnt/parity1/snapraid.parity"],
               content=["/var/snapraid/content", "/mnt/disk1/snapraid.content"])
EDIT = b"# concurrent edit\n"
CHANGED = "snapraid.conf changed during save and was not replaced"
RETAINED = "; fstab could not be restored, so its new line may remain and mount at boot"


def identity(serial, cmdline, mounts, nonce):
    tag = "hc086-disposable-" + str(uuid.UUID(nonce, version=4))
    require(tag == "hc086-disposable-" + nonce and serial == tag and
            "hc086=" + nonce in cmdline.split(), "Disposable VM identity mismatch")
    entries = [line.split() for line in mounts.splitlines()]
    matches = [row for row in entries if row[4] == "/etc"]
    require(len(matches) == 1 and matches[0][3] == "/" and
            matches[0][-3:-1] == ["tmpfs", tag] and
            all(row[2] != matches[0][2] for row in entries if row[4] != "/etc") and
            not any(row[4].startswith("/etc/") for row in entries),
            "Need a unique, dedicated synthetic /etc tmpfs without submounts")


def diskless(block):
    for item in block.iterdir():
        if re.fullmatch(r"loop\d+", item.name):
            require((item / "size").read_text().strip() == "0" and
                    "loop" not in {entry.name for entry in item.iterdir()},
                    "Active or backed loop device")
        else:
            require(re.fullmatch(r"(ram|zram)\d+", item.name), "Use a diskless RAM guest")
            if item.name.startswith("zram") and "backing_dev" in {e.name for e in item.iterdir()}:
                require((item / "backing_dev").read_text().strip() == "none", "Backed zram")


def isolation(nonce, expected, evidence):
    require(re.fullmatch("[a-f0-9]{64}", evidence.get("inventory_sha256", "")) and
            evidence.get("nonce") == nonce and evidence.get("deb_sha256") == expected and
            all(evidence.get(k) is True for k in ("no_shares", "no_persistence", "no_passthrough")),
            "Missing operator isolation evidence")
    print("Operator inventory SHA256", evidence["inventory_sha256"])


def guest(nonce):
    require(os.geteuid() == 0 and run("systemd-detect-virt") in ("kvm", "qemu") and
            Path("/proc/1/ns/mnt").samefile("/proc/self/ns/mnt"), "Need the designated VM")
    diskless(Path("/sys/block"))
    require({item.name for item in Path("/sys/class/net").iterdir()} == {"lo"},
            "Use loopback only")
    identity(Path("/sys/class/dmi/id/product_serial").read_text().strip(),
             Path("/proc/cmdline").read_text(), Path("/proc/self/mountinfo").read_text(), nonce)
    os_id = dict(line.split("=", 1) for line in Path("/usr/lib/os-release").read_text().splitlines()
                 if "=" in line)
    release = tuple(os_id[k].strip('"') for k in ("ID", "VERSION_ID"))
    require(release in {("debian", "13"), ("ubuntu", "26.10"), ("ubuntu", "26.04"),
                        ("ubuntu", "22.04")}, "Unsupported guest")
    print("Guest", *release, os.uname().release, nonce)


def digest(path):
    with path.open("rb") as stream:
        return hashlib.sha256(stream.read()).hexdigest()


def package(expected):
    deb = Path("/run/hc086.deb")
    require(re.fullmatch("[a-f0-9]{64}", expected) and digest(deb) == expected,
            "Candidate package hash mismatch")
    for field in ("Package", "Version", "Architecture"):
        require(run("dpkg-deb", "-f", str(deb), field) ==
                run("dpkg-query", "-W", "-f=${" + field + "}", "homelab-control"),
                "Installed package mismatch")
    pending = {*diag["FILES"], diag["HELPER"]}
    with subprocess.Popen(["dpkg-deb", "--fsys-tarfile", deb], stdout=subprocess.PIPE) as proc:
        with tarfile.open(fileobj=proc.stdout, mode="r|") as archive:
            for entry in archive:
                path = Path("/") / entry.name
                if path in pending:
                    require(entry.isfile() and entry.uid == path.stat().st_uid == 0 and
                            entry.mode == path.stat().st_mode & 0o7777 and
                            archive.extractfile(entry).read() == path.read_bytes(),
                            f"Installed payload mismatch at {path}")
                    pending.remove(path)
        proc.stdout.read()
        require(proc.wait() == 0 and not pending, "Incomplete candidate payload")
    require(diag["check"](), "Opt-in must already be active")
    prop = diag["prop"]
    socket = diag["SOCKET"]
    require(prop(socket, "FragmentPath") == str(diag["SYSTEM"] / socket)
            and prop(socket, "DropInPaths") == "" and prop(socket, "NeedDaemonReload") == "no"
            and prop(socket, "SubState") == "listening"
            and prop(diag["BASE"] + "@diagnostic.service", "DropInPaths") ==
            str(diag["SYSTEM"] / diag["DROP"]), "Unexpected guest unit or override")
    print("Deb and helper SHA256", expected, digest(diag["HELPER"]))


def post(action, headers, payload):
    # Fixed loopback TLS, normal trust chain. No redirects, retries or token logging.
    conn = http.client.HTTPSConnection("127.0.0.1", 9443, timeout=90)
    try:
        conn.request("POST", "/api/v1/mergerfs/pool/" + action, json.dumps(payload), headers)
        response = conn.getresponse()
        require(response.status == 200, f"{action} returned HTTP {response.status}")
        return json.loads(response.read(65536))
    finally:
        conn.close()


def label(pid):
    require(Path(f"/proc/{pid}/attr/apparmor/current").read_text().strip() == LABEL,
            "Unexpected confinement label")


def observe_helper(future):
    end = time.monotonic() + 6
    while time.monotonic() < end and not future.done():
        units = run("systemctl", "list-units", "--state=activating", "--plain", "--no-legend",
                    "--full", diag["BASE"] + "@*.service").splitlines()
        if units:
            require(len(units) == 1, "Concurrent helper")
            unit = units[0].split()[0]
            pid = int(diag["prop"](unit, "MainPID"))
            proc = Path(f"/proc/{pid}")
            if pid and (proc / "exe").samefile(diag["HELPER"]):
                label(pid)
                diag["binding"](unit)
                require((proc / "root/etc").samefile(ETC), "Wrong target namespace")
                for fd in (proc / "fd").iterdir():
                    if fd.exists() and fd.samefile(ETC):
                        time.sleep(.15)
                        require(not future.done() and fd.samefile(ETC), "No stable directory descriptor")
                        print(unit, pid, LABEL, "synthetic directory open")
                        return pid, int(fd.name)
        time.sleep(.03)
    raise RuntimeError("No confined helper observed")


def barrier():
    # Linux fanotify. Mark only the synthetic file, after the initial reads.
    libc = ctypes.CDLL(None, use_errno=True)
    fd = libc.fanotify_init(4 | 1, os.O_RDONLY)  # FAN_CLASS_CONTENT | FAN_CLOEXEC
    require(fd >= 0, "Need FAN_CLASS_CONTENT")
    if libc.fanotify_mark(fd, 1, ctypes.c_uint64(0x10000), -100, bytes(S)) != 0:
        os.close(fd)
        raise RuntimeError("Cannot mark synthetic snapraid.conf for FAN_OPEN_PERM")
    return fd


def conflict(fd, pid, external):
    require(select.select([fd], [], [], 5)[0], "Missing SnapRAID comparison")
    size, version, _, meta, mask, event, actor = struct.unpack("=IBBHQii", os.read(fd, 24))
    try:
        require((size, version, meta, mask, actor) == (24, 3, 24, 0x10000, pid)
                and os.path.samestat(os.fstat(event), S.stat()), "Unexpected fanotify event")
        label(pid)
        verify(F, TABLE, 0o640)
        if external:
            with F.open("ab") as stream:
                stream.write(EDIT)
        require(os.write(fd, struct.pack("=iI", event, 1)) == 8, "FAN_ALLOW failed")
    finally:
        os.close(event)


def verify(path, data, mode):
    info = path.lstat()
    require(info.st_mode == 0o100000 | mode and info.st_uid == os.geteuid() and info.st_nlink == 1
            and path.read_bytes() == data, f"Wrong bytes or mode for {path}")
    print(path.name, oct(mode), hashlib.sha256(data).hexdigest())


def unchanged():
    verify(F, OLD, 0o640)
    verify(S, HEADER, 0o600)
    require(not os.path.lexists(FB) and not os.path.lexists(SB)
            and not any(ETC.glob(".fstab*.hc-*")) and not any(ETC.glob(".snapraid.conf*.hc-*")),
            "Unexpected backup or temporary file")
    return [(st.st_dev, st.st_ino, st.st_mtime_ns, st.st_ctime_ns)
            for st in (F.stat(), S.stat())]


def contention(result, start, finish, pid, fd, journal):
    # ErrBusy shares this summary with other errors. Require independent syscall evidence.
    op = result.get("operation_id")
    require(isinstance(op, str) and op.strip() and type(result.get("exit_code")) is int and
            result == dict(operation_id=op, action="persist", outcome="failed", exit_code=0,
                           message="array definition was not written") and 10 <= finish - start < 20,
            "Expected held-lock failure within the timeout window")
    times = []
    for line in journal.splitlines():
        row = json.loads(line)
        stamp = int(row["__MONOTONIC_TIMESTAMP"]) / 1_000_000
        if not start <= stamp <= finish:
            continue
        fields = set(row["MESSAGE"].split())
        if not ({"type=1300", "SYSCALL", "type=SYSCALL"} & fields):
            continue
        # Native Linux x86-64 and arm64. Audit syscall arguments are hexadecimal.
        if not ({"arch=c000003e", "syscall=73"} <= fields or
                {"arch=c00000b7", "syscall=32"} <= fields):
            continue
        if {f"pid={pid}", f'a0={fd:x}', "a1=6", f'exe="{diag["HELPER"]}"'} <= fields:
            require({"success=no", "exit=-11"} <= fields, "Unexpected flock result")
            times.append(stamp)
    require(len(times) >= 2 and times[-1] - times[0] >= 9.5 and finish - times[-1] <= .5 and
            all(0 <= b - a <= .5 for a, b in zip(times, times[1:])),
            "Missing sustained LOCK_EX|LOCK_NB EAGAIN evidence")
    print("Contended", op, pid, fd, len(times), times[0], times[-1], finish - start)


def save(headers, case):
    plan = post("plan", headers, REQUEST)
    require(plan["action"] == "persist" and plan["risk"] == "disruptive" and
            plan["step_up_required"] is True and plan["argv"] == [] and plan["token"],
            "Unexpected plan")
    with concurrent.futures.ThreadPoolExecutor(1) as pool:
        directory = os.open(ETC, os.O_DIRECTORY | os.O_NOFOLLOW)
        mark = None
        try:
            fcntl.flock(directory, fcntl.LOCK_EX | fcntl.LOCK_NB)
            before = unchanged()
            since = int(time.time())
            start = time.monotonic()
            future = pool.submit(post, "apply", headers, dict(REQUEST, token=plan["token"]))
            pid, fd = observe_helper(future)
            require(unchanged() == before, "Write before lock release")
            if case == "contended":
                # Observe the completed response before closing the lock descriptor.
                result = future.result()
                finish = time.monotonic()
                logs = run("journalctl", "-b", "--since=@" + str(since), "--no-pager",
                           "-o", "json", "--output-fields=MESSAGE",
                           "_TRANSPORT=audit", "_TRANSPORT=kernel")
                contention(result, start, finish, pid, fd, logs)
                require(unchanged() == before, "Target changed under contention")
                return result["operation_id"]
            if case != "healthy":
                S.write_bytes(HEADER + EDIT)
                mark = barrier()
            fcntl.flock(directory, fcntl.LOCK_UN)
            if mark is not None:
                conflict(mark, pid, case == "external")
        finally:
            if mark is not None:
                os.close(mark)
            os.close(directory)
        result = future.result()
    outcome(result, case)
    return result["operation_id"]


def outcome(result, case):
    healthy = case == "healthy"
    external = case == "external"
    message = "array definition written" if healthy else CHANGED + (RETAINED if external else "")
    require(result["operation_id"] and result["action"] == "persist" and
            result["outcome"] == ("succeeded" if healthy else "failed") and
            result["message"] == message, "Unexpected outcome. Inspect both files before any retry.")
    verify(FB, OLD, 0o600)
    verify(F, TABLE if healthy else TABLE + EDIT if external else OLD, 0o640)
    verify(S, CONF if healthy else HEADER + EDIT, 0o600)
    if healthy:
        verify(SB, HEADER, 0o600)
    else:
        require(not os.path.lexists(SB), "Unexpected SnapRAID backup")
    print(case, result["operation_id"], message)


def denial_record(line, pid):
    fields = set(line.split())
    return {'apparmor="DENIED"', 'operation="open"', 'profile="hc-mergerfs-apply"',
            f'name="{NEG}"', f'pid={pid}', 'denied_mask="w"'} <= fields


def negative():
    # Same credentials and inode, no truncation. Only the child changes label.
    os.close(os.open(NEG, os.O_WRONLY | os.O_NOFOLLOW))
    start = int(time.time())
    reader, writer = os.pipe()
    pid = os.fork()
    if not pid:
        os.close(writer)
        try:
            with open("/proc/self/attr/apparmor/current", "wb", buffering=0) as attr:
                attr.write(b"changeprofile hc-mergerfs-apply")
            if os.read(reader, 1) == b"1":
                try:
                    os.close(os.open(NEG, os.O_WRONLY | os.O_NOFOLLOW))
                except PermissionError as error:
                    if error.errno == 13:
                        os._exit(0)
        finally:
            os._exit(1)
    os.close(reader)
    try:
        for _ in range(100):
            try:
                label(pid)
                break
            except RuntimeError:
                time.sleep(.01)
        label(pid)
        os.write(writer, b"1")
    finally:
        os.close(writer)
        _, status = os.waitpid(pid, 0)
    require(status == 0, "Missing EACCES under the confined label")
    verify(NEG, OLD, 0o600)
    for _ in range(10):
        logs = run("journalctl", "-k", "--since=@" + str(start), "--no-pager", "-o", "cat")
        for line in logs.splitlines():
            if denial_record(line, pid):
                print("Same-label probe, DAC control opened, confined EACCES", line)
                return
        time.sleep(.2)
    raise RuntimeError("No corroborating kernel AppArmor denial")


def empty():
    for path in (F, S, FB, SB, NEG):
        require(not os.path.lexists(path), f"Refusing existing {path}")
    require(not any(ETC.glob(".fstab*.hc-*")) and not any(ETC.glob(".snapraid.conf*.hc-*")),
            "Unexpected temporary files")


def seed(path, data, mode):
    with path.open("xb") as stream:
        stream.write(data)
        os.fchmod(stream.fileno(), mode)


def main(args):
    require(len(args) == 3 and args[0] == "--disposable-save-test",
            "Requires explicit disposable opt-in, VM nonce and approved deb SHA256")
    _, nonce, expected = args
    os.environ.clear()
    os.environ.update(PATH="/usr/sbin:/usr/bin", LC_ALL="C")
    os.umask(0o077)
    guest(nonce)
    isolation(nonce, expected, json.loads(Path("/run/hc086-isolation.json").read_text()))
    empty()
    package(expected)
    seed(NEG, OLD, 0o600)
    negative()
    NEG.unlink()
    auth = json.load(sys.stdin)
    headers = {"Origin": "https://127.0.0.1:9443", "Content-Type": "application/json",
               "Cookie": auth["cookie"], "X-CSRF-Token": auth["csrf"]}
    operations = set()
    for index, case in enumerate(("healthy", "undo", "external", "healthy")):
        guest(nonce)
        empty()
        seed(F, OLD, 0o640)
        seed(S, HEADER, 0o600)
        if index == 0:
            denied = save(headers, "contended")
            operations.add(denied)
            # Keep both verified originals for a fresh plan after lock release.
            guest(nonce)
        op = save(headers, case)
        require(op not in operations, "Reused operation ID")
        operations.add(op)
        for path in ((F, S, FB, SB) if case == "healthy" else (F, S, FB)):
            path.unlink()
        empty()
    package(expected)
    print("Synthetic cases completed and fixture files removed. Discard this guest.")


if __name__ == "__main__":
    try:
        main(sys.argv[1:])
    except Exception as error:
        # No traceback or response bodies containing session data.
        print("STOP. Preserve evidence, discard guest. No retry.",
              str(error) if isinstance(error, RuntimeError) else type(error).__name__,
              file=sys.stderr)
        sys.exit(1)
