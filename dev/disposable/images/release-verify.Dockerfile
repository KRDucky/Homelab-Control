# SPDX-FileCopyrightText: 2026 The Homelab Control Authors
# SPDX-License-Identifier: GPL-3.0-or-later

# Build from stdin without a context. Only the signed Debian snapshot supplies OS tools.
FROM docker.io/library/debian:trixie@sha256:db311a288aef4e4e0a3c2c1de9a948150774c7a16ac449fc117c899faff8902c
ARG uid
RUN . /etc/os-release && test "$ID:$VERSION_ID:$VERSION_CODENAME" = debian:13:trixie && \
    echo 'deb [signed-by=/usr/share/keyrings/debian-archive-keyring.gpg] http://snapshot.debian.org/archive/debian/20261222T000000Z/ trixie main' >/etc/apt/sources.list && \
    echo 'Dir::Etc::sourceparts "-";' >/etc/apt/apt.conf.d/99snapshot && \
    apt-get update --error-on=any && apt-get install -y --no-install-recommends ca-certificates python3-venv xz-utils && \
    useradd -m -u "$uid" verifier

USER verifier
ENV PATH=/home/verifier/tools/bin:${PATH}
# Wheel-only setup, no implicit resolution or source builds. Fail on missing requirements.
RUN python3 -m venv /home/verifier/tools && \
    printf '%s\n' \
      'spdx-tools==0.8.3 --hash=sha256:638fd9bd8be61901316eb6d063574e16d5403a1870073ec4d9241426a997501a' \
      'beartype==0.19.0 --hash=sha256:33b2694eda0daf052eb2aff623ed9a8a586703bbf0a90bbc475a83bbf427f699' \
      'click==8.1.8 --hash=sha256:63c132bbbed01578a06712a2d1f497bb62d9c1c0d329b7903a866228027263b2' \
      'license-expression==30.4.4 --hash=sha256:421788fdcadb41f049d2dc934ce666626265aeccefddd25e162a26f23bcbf8a4' \
      'boolean.py==5.0 --hash=sha256:ef28a70bd43115208441b53a045d1549e2f0ec6e3d08a9d142cbc41c1938e8d9' \
      'ply==3.11 --hash=sha256:096f9b8350b65ebd2fd1346b12452efe5b9607f7482813ffca50c22722a807ce' \
      'PyYAML==6.0.2 --hash=sha256:70b189594dbe54f75ab3a1acec5f1e3faa7e8cf2f1e08d9b561cb41b845f69d5' \
      'rdflib==7.1.4 --hash=sha256:72f4adb1990fa5241abd22ddaf36d7cafa5d91d9ff2ba13f3086d339b213d997' \
      'pyparsing==3.2.3 --hash=sha256:a749938e02d6fd0b59b356ca504a24982314bb090c383e3cf201c95ef7e2bfcf' \
      'semantic-version==2.10.0 --hash=sha256:de78a3b8e0feda74cabc54aab2da702113e33ac9d9eb9d2389bcf1f58b7d9177' \
      'uritools==4.0.3 --hash=sha256:bae297d090e69a0451130ffba6f2f1c9477244aa0a5543d66aed2d9f77d0dd9c' \
      'xmltodict==0.14.2 --hash=sha256:20cc7d723ed729276e808f26fb6b3599f786cbc37e06c65e192ba77c40f20aac' \
      > /home/verifier/requirements.txt && \
    /home/verifier/tools/bin/python3 -m pip --isolated install --disable-pip-version-check --no-cache-dir \
      --require-hashes --no-deps --only-binary=:all: -r /home/verifier/requirements.txt && \
    /home/verifier/tools/bin/python3 -m pip check && pyspdxtools --help >/dev/null
