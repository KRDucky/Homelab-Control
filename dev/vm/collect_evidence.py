# SPDX-FileCopyrightText: 2026 The Homelab Control Authors
# SPDX-License-Identifier: GPL-3.0-or-later
"""Copy only regular guest evidence into a fresh private staging directory."""
from pathlib import Path
import shutil
import sys
import tarfile


MIB = 1024 * 1024
CONSOLE = 16 * MIB
ARCHIVE = 128 * MIB
PAYLOAD = 96 * MIB
ENTRIES = 2048
RESERVE = 64 * MIB
CHUNK = 64 * 1024


def require_space(directory, size):
    if shutil.disk_usage(directory).free < size + RESERVE:
        raise OSError("insufficient evidence space")


def receive(src, path, limit, echo=None):
    require_space(path.parent, limit)
    remaining = limit
    with path.open("xb") as dst:
        # Probe one byte past the boundary. EOF at exactly the limit is valid.
        while data := src.read1(min(CHUNK, remaining + 1)):
            if len(data) > remaining:
                raise ValueError("guest stream exceeds size limit")
            dst.write(data)
            remaining -= len(data)
            if echo is not None:
                echo.write(data)
                echo.flush()


def collect(archive, dest):
    length = Path(archive).stat().st_size
    if length > ARCHIVE or length < 1024 or length % 512:
        raise ValueError("invalid guest archive length")
    with tarfile.open(archive, "r:") as tar:
        plan = []
        total = 0
        for entry in tar:
            if len(plan) >= ENTRIES or entry.size < 0 or entry.size > PAYLOAD - total:
                raise ValueError("guest evidence exceeds extraction limits")
            parts = entry.name.split("/")
            if parts[0] != "out" or any(part in ("", ".", "..") for part in parts):
                raise ValueError("unexpected evidence path")
            # A tar may name a child without an explicit directory header.
            if any(part in ("guest-console.log", "host-environment.txt") for part in parts[1:]):
                raise ValueError("reserved host evidence name")
            path = dest.joinpath(*parts[1:])
            if entry.isdir():
                if entry.size:
                    raise ValueError("unexpected directory data")
            elif not entry.isfile() or entry.issparse() or len(parts) == 1:
                raise ValueError("unexpected evidence entry")
            total += entry.size
            plan.append((entry, path))

        # tarfile may stop at a malformed later header. Require only zero
        # padding from the last member through both end blocks and EOF.
        tar.fileobj.seek(tar.offset)
        if length - tar.offset < 1024:
            raise ValueError("incomplete guest archive")
        while block := tar.fileobj.read(CHUNK):
            if block != bytes(len(block)):
                raise ValueError("invalid guest archive trailer")

        # The temporary archive and console still exist at this point.
        require_space(dest.parent, total + CONSOLE + MIB + len(plan) * 8192)
        dest.mkdir(mode=0o700)
        for entry, path in plan:
            if entry.isdir():
                path.mkdir(exist_ok=True)
            else:
                with tar.extractfile(entry) as src, path.open("xb") as dst:
                    shutil.copyfileobj(src, dst, CHUNK)
                    if dst.tell() != entry.size:
                        raise ValueError("short guest evidence")
    if not (dest / "SUMMARY.txt").is_file():
        raise ValueError("missing guest summary")


if __name__ == "__main__":
    mode, path, *args = sys.argv[1:]
    if mode == "console":
        receive(sys.stdin.buffer, Path(path), CONSOLE, sys.stdout.buffer)
    elif mode == "archive":
        receive(sys.stdin.buffer, Path(path), ARCHIVE)
    elif mode == "extract":
        collect(path, Path(*args))
    else:
        raise ValueError("unknown evidence operation")
