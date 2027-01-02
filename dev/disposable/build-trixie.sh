#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 The Homelab Control Authors
# SPDX-License-Identifier: GPL-3.0-or-later

# On a disposable CI runner, read the build steps on stdin. Pass only the checkout,
# read-only toolchains and explicit build variables, never the runner home or socket.
set -euo pipefail
test "$(id -u)" -ne 0
test -d .git
go_root=$(go env GOROOT)
node_bin=$(command -v node)
node_root=$(dirname "$(dirname "$(readlink -f "$node_bin")")")
test -x "$node_root/bin/npm"
rust_root=$(rustc +"$1" --print sysroot)
image=$(docker build -q --build-arg "uid=$(id -u)" - <<'DOCKER'
FROM docker.io/library/debian:trixie@sha256:db311a288aef4e4e0a3c2c1de9a948150774c7a16ac449fc117c899faff8902c
ARG uid
RUN . /etc/os-release && test "$ID:$VERSION_ID:$VERSION_CODENAME" = debian:13:trixie && cat /etc/debian_version
RUN apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
    build-essential ca-certificates curl file git lintian musl-tools procps python3-venv shellcheck unzip xz-utils \
    && useradd -m -u "$uid" builder
ENV HOME=/home/builder PATH=/opt/go/bin:/opt/node/bin:/opt/rust/bin:/home/builder/go/bin:/tmp/spdx/bin:${PATH} \
    GOTOOLCHAIN=local CC_x86_64_unknown_linux_musl=musl-gcc
USER builder
DOCKER
)
steps=$(cat)
test -n "$steps"
exec docker run --rm --cap-drop=ALL --security-opt=no-new-privileges \
  -v "$PWD:/src" -w /src -v "$go_root:/opt/go:ro" -v "$node_root:/opt/node:ro" \
  -v "$rust_root:/opt/rust:ro" -e CI=true -e GITHUB_ACTIONS=true -e VERSION \
  "$image" bash -euo pipefail -c "$steps"
