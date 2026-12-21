# SPDX-FileCopyrightText: 2026 The Homelab Control Authors
# SPDX-License-Identifier: GPL-3.0-or-later

"""Measure only fresh, unprivileged Linux children built by this checkout."""

import contextlib
import hashlib
import http.client
import json
import os
from pathlib import Path
import pwd
import re
import secrets
import subprocess
import tempfile
import time

BIN = Path(__file__).resolve().parents[2] / "build"


@contextlib.contextmanager
def child(directory, binary, *args):
    with subprocess.Popen(
        [BIN / binary, *args], cwd=directory, env={"PATH": "/usr/bin:/bin"},
        stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
    ) as proc:
        try:
            yield proc
        finally:
            proc.terminate()
            try:
                proc.wait(timeout=5)
            except subprocess.TimeoutExpired:
                proc.kill()


def listener(proc):
    # The kernel picks an ephemeral port. Match the listener to this child's
    # socket inode before sending credentials. Never probe a configured port.
    root = Path("/proc") / str(proc.pid)
    sockets = set()
    for fd in (root / "fd").iterdir():
        with contextlib.suppress(FileNotFoundError):
            sockets.add(os.readlink(fd))
    with (root / "net/tcp").open() as table:
        for row in table:
            cols = row.split()
            if cols[3] == "0A" and cols[1].startswith("0100007F:") and f"socket:[{cols[9]}]" in sockets:
                return int(cols[1].split(":")[1], 16)
    return None


def memory(proc):
    root = Path("/proc") / str(proc.pid)
    if proc.poll() is not None:
        raise RuntimeError("test child exited")
    fields = {}
    for name in ("smaps_rollup", "status"):
        for line in (root / name).read_text().splitlines():
            key, _, value = line.partition(":")
            if key in ("Rss", "Pss", "Private_Dirty", "VmHWM"):
                fields[key] = int(value.split()[0])
    if len(fields) != 4:
        raise RuntimeError("missing Linux process metrics")
    return fields


def request(port, path, *, login=None, cookie=None):
    headers = {}
    if cookie:
        headers["Cookie"] = cookie
    if login:
        headers.update({"Origin": f"http://127.0.0.1:{port}", "Content-Type": "application/json"})
    with contextlib.closing(http.client.HTTPConnection("127.0.0.1", port, timeout=15)) as client:
        client.request("POST" if login else "GET", path, login, headers)
        res = client.getresponse()
        if res.status != 200:
            raise RuntimeError(f"{path}: HTTP {res.status}")
        body = res.read(8 << 20)
        if login:
            return res.getheader("Set-Cookie").split(";", 1)[0]
        return body


def measure(directory):
    account = pwd.getpwuid(os.getuid()).pw_name
    password = secrets.token_urlsafe(24)
    # ADR 0018: system accounts. A test-only stand-in broker answers
    # auth.verify for hc-api; fixture passwd/group files hold the account.
    etc = directory / "etc"
    etc.mkdir(mode=0o700)
    (etc / "passwd").write_text("admin:x:1000:1000::/home/admin:/bin/bash\n")
    (etc / "group").write_text("sudo:x:27:admin\n")
    (directory / "accounts.json").write_text(json.dumps({"admins": {"admin": password}, "others": {}}))
    auth_sock = directory / "auth.sock"
    sock = directory / "broker.sock"
    fake = subprocess.Popen(
        ["python3", "-I", Path(__file__).resolve().parent / "fake_broker.py", auth_sock, directory / "accounts.json"],
        cwd=directory, stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
    )
    with contextlib.ExitStack() as stack:
        stack.callback(fake.wait, 5)
        stack.callback(fake.terminate)
        for _ in range(200):
            if auth_sock.is_socket():
                break
            time.sleep(0.05)
        else:
            raise TimeoutError("test broker startup")
        return measure_with(directory, account, password, sock, auth_sock)


def measure_with(directory, account, password, sock, auth_sock):
    # The real development broker runs only so its memory is measured; hc-api
    # signs in through the test-only stand-in on auth_sock (ADR 0018).
    with child(directory, "hc-broker", "-dev-non-root", "-service-user", account,
               "-socket", sock, "-audit-log", "audit.jsonl", "-operations-journal", "ops.jsonl",
               "-modules-config", "modules.json") as broker, child(
        directory, "hc-api", "-dev-insecure-http", "-listen", "127.0.0.1:0",
        "-broker-socket", auth_sock, "-dev-etc-dir", directory / "etc", "-state-db", directory / "state.db",
        "-modules-config", "modules.json", "-files-config", "files.json",
        "-snapraid-config", "snapraid.conf",
    ) as api:
        for _ in range(200):
            if broker.poll() is not None or api.poll() is not None:
                raise RuntimeError("test child failed to start")
            if sock.is_socket() and (port := listener(api)):
                break
            time.sleep(0.05)
        else:
            raise TimeoutError("local startup")
        request(port, "/api/v1/health")
        results = {}

        def record(phase):
            results[phase] = {"api": memory(api), "broker": memory(broker)}

        record("ready")
        index = request(port, "/")
        assets = re.findall(rb'"/assets/([\w.-]+\.(?:js|css))"', index)
        if not assets:
            raise RuntimeError("missing embedded UI")
        for asset in assets:
            request(port, "/assets/" + asset.decode("ascii"))
        login = json.dumps({"username": "admin", "password": password})
        cookies = [request(port, "/api/v1/auth/login", login=login) for _ in range(5)]
        sessions = json.loads(request(port, "/api/v1/auth/sessions", cookie=cookies[0]))
        if len(set(cookies)) != 5 or len(sessions["sessions"]) != 5 or not sessions["persistent"]:
            raise RuntimeError("five separate SQLite sessions required")
        record("five")
        for i in range(4):
            if i:
                time.sleep(2.1)  # expire the two-second overview cache
            for cookie in cookies:
                request(port, "/api/v1/host/overview", cookie=cookie)
            record(f"overview{i + 1}")
        time.sleep(5)
        record("idle5s")
        return results


if __name__ == "__main__":
    if os.geteuid() == 0:
        raise SystemExit("run as a non-root user")
    with tempfile.TemporaryDirectory(prefix="hc040-") as tmp:
        digest = {}
        for name in ("hc-api", "hc-broker"):
            with (BIN / name).open("rb") as binary:
                digest[name] = hashlib.file_digest(binary, "sha256").hexdigest()
        print(json.dumps({"sha256": digest, "KiB": measure(Path(tmp))}))
