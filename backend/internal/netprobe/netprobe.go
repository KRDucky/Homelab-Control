// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

// Package netprobe is the hc-net-probe helper: it reads the live kernel
// firewall ruleset with the distribution's own nft tool. It runs exactly two
// fixed read-only commands, `nft -j list ruleset` and `nft list ruleset`, and
// takes no arguments from the caller. It never changes the ruleset.
package netprobe

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"time"

	"homelab-control/backend/internal/netinfo"
	"homelab-control/backend/internal/storageprobe"
)

// ProtocolVersion, Request and Result are netinfo's, so the broker can use
// them without linking this package's exec code.
const ProtocolVersion = netinfo.NetProbeVersion

// MaxOutput caps each command's stdout. A larger ruleset is reported as
// truncated, never silently cut.
const MaxOutput = 1 << 20

// Timeout bounds each command.
const Timeout = 10 * time.Second

type (
	Request = netinfo.NetProbeRequest
	Result  = netinfo.NetProbeResult
)

// nftCandidates are the fixed places the nftables package installs nft.
var nftCandidates = []string{"/usr/sbin/nft", "/sbin/nft", "/usr/bin/nft"}

// Argv returns the two fixed argument lists (without the binary).
func Argv() (jsonArgs, textArgs []string) {
	return []string{"-j", "list", "ruleset"}, []string{"list", "ruleset"}
}

// UnmarshalRequest decodes a request and refuses anything but the version.
func UnmarshalRequest(b []byte) (Request, error) {
	var req Request
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return Request{}, err
	}
	if req.Version != ProtocolVersion {
		return Request{}, fmt.Errorf("protocol version %d unsupported", req.Version)
	}
	return req, nil
}

// Run reads the live ruleset. lookup finds a trusted nft binary (nil uses the
// shared root-owned-binary check); it is a seam for tests.
func Run(ctx context.Context, lookup func([]string) (string, error)) Result {
	res := Result{Version: ProtocolVersion}
	if lookup == nil {
		lookup = storageprobe.SecureToolPath
	}
	nft, err := lookup(nftCandidates)
	if err != nil {
		res.Unavailable = "nft (package nftables) is not installed in a trusted location"
		return res
	}
	jsonArgs, textArgs := Argv()
	out, trunc, err := run(ctx, nft, jsonArgs)
	if err != nil {
		res.Unavailable = "nft -j list ruleset failed: " + err.Error()
		return res
	}
	if trunc {
		// Cut-off JSON cannot be parsed; send none and say why.
		res.JSONTruncated, res.Truncated = true, true
	} else {
		res.JSON = out
	}
	out, trunc, err = run(ctx, nft, textArgs)
	if err != nil {
		res.Errors = append(res.Errors, "nft list ruleset failed: "+err.Error())
	} else {
		res.Text = out
		res.Truncated = res.Truncated || trunc
	}
	return res
}

// capped keeps at most MaxOutput bytes. The buffer is a field, not embedded:
// an embedded bytes.Buffer would give capped a ReadFrom method, and io.Copy
// (used by os/exec) would call it and skip the cap.
type capped struct {
	buf  bytes.Buffer
	over bool
}

func (c *capped) Write(p []byte) (int, error) {
	room := MaxOutput - c.buf.Len()
	if len(p) > room {
		c.over = true
		if room > 0 {
			c.buf.Write(p[:room])
		}
		return len(p), nil
	}
	return c.buf.Write(p)
}

func run(ctx context.Context, bin string, args []string) (string, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	var stdout capped
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		return "", false, errors.New("timed out")
	}
	if err != nil {
		msg := bytes.TrimSpace(stderr.Bytes())
		if len(msg) > 200 {
			msg = msg[:200]
		}
		return "", false, fmt.Errorf("%v: %s", err, msg)
	}
	return stdout.buf.String(), stdout.over, nil
}
