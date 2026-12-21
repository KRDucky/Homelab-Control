// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

// Command hc-files-perms is the M12-2 ownership and permission helper (owner
// 2026-12-18: "Let HomeControl run Chown and Chmod"). It reads one closed
// request from stdin (scan, apply, dirscan or mkdir), re-resolves every
// {root, path} selection against the file manager's root-owned allow-list
// /etc/homelab-control/files.json, and writes one result to stdout. It is
// socket-activated for the broker's files.permissions.* and
// docker.onboarding.* ops, holds only the file-ownership capabilities, runs
// no program and opens no network or Docker socket.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"homelab-control/backend/internal/fileroots"
	"homelab-control/backend/internal/filesperms"
	"homelab-control/backend/internal/filesperms/walk"
)

const maxRequestBytes = 64 << 10

func main() {
	set, err := fileroots.Load(fileroots.DefaultPath, true)
	if err != nil {
		// No usable roots: every selection is refused as unknown_root.
		fmt.Fprintln(os.Stderr, "hc-files-perms: file roots:", err)
	}
	if err := run(os.Stdin, os.Stdout, resolver(set)); err != nil {
		fmt.Fprintln(os.Stderr, "hc-files-perms:", err)
		os.Exit(1)
	}
}

func resolver(set fileroots.Set) walk.Resolver {
	return func(id string) (string, bool) {
		r, ok := set.Resolve(id)
		return r.Path, ok
	}
}

func run(in io.Reader, out io.Writer, resolve walk.Resolver) error {
	b, err := io.ReadAll(io.LimitReader(in, maxRequestBytes+1))
	if err != nil {
		return err
	}
	if len(b) > maxRequestBytes {
		return errors.New("request too large")
	}
	var req filesperms.Request
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return fmt.Errorf("request: %w", err)
	}
	if dec.Decode(new(json.RawMessage)) != io.EOF {
		return errors.New("trailing request data")
	}
	res := walk.New(resolve).Run(req)
	body, err := json.Marshal(res)
	if err != nil {
		return err
	}
	_, err = out.Write(append(body, '\n'))
	return err
}
