// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

// Command hc-storage-apply is the storage write helper (ADR 0019). It is
// socket-activated, one request per connection: it reads one
// storageapply.Request on stdin and writes one storageapply.Result on stdout.
// It re-reads the disk on every call and runs only storageapply.ValidArgv
// commands. One storage write runs at a time on the host.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"homelab-control/backend/internal/hostinfo"
	"homelab-control/backend/internal/storageapply"
	"homelab-control/backend/internal/storagecap"
)

const maxRequestBytes = 64 << 10

// lockPath serializes storage writes across helper instances (the socket
// starts one instance per connection). RuntimeDirectory keeps it in /run.
var lockPath = "/run/homelab-control-storage-apply/write.lock"

func main() {
	// ADR 0019 C-3-6: each command of a multi-command kind is in the journal
	// before it runs (stderr is the journal).
	storageapply.StepLog = func(s string) { fmt.Fprintln(os.Stderr, "hc-storage-apply: running:", s) }
	if err := serve(context.Background(), os.Stdin, os.Stdout, newHost()); err != nil {
		fmt.Fprintln(os.Stderr, "hc-storage-apply:", err)
		os.Exit(1)
	}
}

func serve(ctx context.Context, in io.Reader, out io.Writer, host storageapply.Host) error {
	b, err := io.ReadAll(io.LimitReader(in, maxRequestBytes+1))
	if err != nil {
		return err
	}
	if len(b) > maxRequestBytes {
		return errors.New("request too large")
	}
	var req storageapply.Request
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return fmt.Errorf("request: %w", err)
	}
	body, err := json.Marshal(storageapply.Handle(ctx, host, req, lockPath))
	if err != nil {
		return err
	}
	_, err = out.Write(append(body, '\n'))
	return err
}

// host is the real Host: the devices under /, the installed tools and run.
type host struct {
	storageapply.Disks
	family string
}

func newHost() host {
	family := "unknown"
	if rel, _, err := hostinfo.ReadOSRelease("/etc"); err == nil {
		family = hostinfo.DistroFamily(rel)
	}
	return host{family: family}
}

func (h host) Tooling(kind string) storagecap.Tooling {
	if storageapply.MountKind(kind) {
		return storagecap.Probe(h.family, []storagecap.Spec{{ID: "systemctl", Package: "systemd", Paths: toolCandidates["systemctl"], Required: true}}, nil)
	}
	if kind == storageapply.KindLVMRAIDCreate {
		return storagecap.Probe(h.family, []storagecap.Spec{{ID: "lvm", Package: "lvm2", Paths: toolCandidates["lvm"], Required: true}}, nil)
	}
	id := "mkfs.ext4"
	pkg := map[string]string{"debian": "e2fsprogs", "fedora": "e2fsprogs", "suse": "e2fsprogs", "arch": "e2fsprogs"}[h.family]
	switch kind {
	case storageapply.KindMkfsXFS:
		id, pkg = "mkfs.xfs", "xfsprogs" // the same package name on every family
	case storageapply.KindMkfsBtrfs:
		id = "mkfs.btrfs"
		pkg = map[string]string{"debian": "btrfs-progs", "fedora": "btrfs-progs", "suse": "btrfsprogs", "arch": "btrfs-progs"}[h.family]
	case storageapply.KindPartitionGPT:
		id = "sfdisk"
		pkg = map[string]string{"debian": "fdisk", "fedora": "util-linux", "suse": "util-linux", "arch": "util-linux"}[h.family]
	}
	return storagecap.Probe(h.family, []storagecap.Spec{{ID: id, Package: pkg, Paths: toolCandidates[id], Required: true}}, nil)
}

func (host) Run(ctx context.Context, argv []string, stdin []byte, timeout time.Duration, dev *os.File) (int, []byte, error) {
	return run(ctx, argv, stdin, timeout, dev)
}
