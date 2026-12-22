#!/usr/bin/env python3

# SPDX-FileCopyrightText: 2026 The Homelab Control Authors
#
# SPDX-License-Identifier: GPL-3.0-or-later

"""Test-only stand-in for hc-broker, for the unprivileged e2e (run-hc-e2e.sh).

Since ADR 0018 hc-api signs people in with system accounts whose passwords
the root broker checks (op auth.verify, unix_chkpwd). The unprivileged CI job
cannot run that broker, so this script answers auth.verify from fixture
accounts and refuses every other op as unavailable, like a broker without
that feature. It speaks the broker wire format (backend/internal/broker/proto:
4-byte big-endian length, then JSON). It is never packaged.

Usage: fake_broker.py SOCKET ACCOUNTS_JSON
ACCOUNTS_JSON: {"admins": {"name": "password"}, "others": {"name": "password"}}
"others" have correct passwords but are not administrators (no sudo group).
"""

import json
import os
import socketserver
import struct
import sys

MAX_REQUEST = 1 << 20


def read_frame(f):
    hdr = f.read(4)
    if len(hdr) != 4:
        return None
    (n,) = struct.unpack(">I", hdr)
    if n == 0 or n > MAX_REQUEST:
        return None
    return json.loads(f.read(n))


def write_frame(f, obj):
    b = json.dumps(obj).encode()
    f.write(struct.pack(">I", len(b)) + b)


class Handler(socketserver.StreamRequestHandler):
    def handle(self):
        req = read_frame(self.rfile)
        if req is None:
            return
        if req.get("op") != "auth.verify":
            write_frame(self.wfile, {"v": 1, "ok": False, "error": {"code": "unavailable", "message": "not provided by the test broker"}})
            return
        args = req.get("args") or {}
        user, pw = args.get("username", ""), args.get("password", "")
        if ACCOUNTS["admins"].get(user) == pw:
            result = {"accepted": True}
        elif user in ACCOUNTS["admins"] or ACCOUNTS["others"].get(user) == pw:
            result = {"accepted": False, "reason": "password" if user in ACCOUNTS["admins"] else "account"}
        else:
            result = {"accepted": False, "reason": "account"}
        write_frame(self.wfile, {"v": 1, "ok": True, "result": result})


class Server(socketserver.ThreadingUnixStreamServer):
    daemon_threads = True


if __name__ == "__main__":
    sock, accounts = sys.argv[1], sys.argv[2]
    with open(accounts, encoding="utf-8") as fh:
        ACCOUNTS = json.load(fh)
    if os.path.exists(sock):
        os.unlink(sock)
    with Server(sock, Handler) as srv:
        os.chmod(sock, 0o600)
        srv.serve_forever()
