// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

// Command hc-net-probe is the M11 read-only firewall helper. It reads one
// closed Request from stdin, runs the fixed `nft -j list ruleset` and
// `nft list ruleset`, and writes one Result to stdout. It is socket-activated
// for the broker's network.firewall.config op and changes nothing.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"

	"homelab-control/backend/internal/netprobe"
)

const maxRequestBytes = 4 << 10

func main() {
	if err := run(os.Stdin, os.Stdout, nil); err != nil {
		fmt.Fprintln(os.Stderr, "hc-net-probe:", err)
		os.Exit(1)
	}
}

func run(in io.Reader, out io.Writer, lookup func([]string) (string, error)) error {
	b, err := io.ReadAll(io.LimitReader(in, maxRequestBytes+1))
	if err != nil {
		return err
	}
	if len(b) > maxRequestBytes {
		return fmt.Errorf("request too large")
	}
	if _, err := netprobe.UnmarshalRequest(b); err != nil {
		return fmt.Errorf("request: %w", err)
	}
	body, err := json.Marshal(netprobe.Run(context.Background(), lookup))
	if err != nil {
		return err
	}
	_, err = out.Write(append(body, '\n'))
	return err
}
