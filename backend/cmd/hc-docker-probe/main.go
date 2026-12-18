// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

// Command hc-docker-probe is the M12-1 read-only Docker helper. It reads one
// closed request from stdin (endpoints, inventory of one configured endpoint,
// or onboarding detect), sends fixed GET requests to the configured Docker
// sockets, and writes one redacted result to stdout. It is socket-activated
// for the broker's docker.* read ops and changes nothing.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"

	"homelab-control/backend/internal/dockerinfo"
	"homelab-control/backend/internal/dockerprobe"
)

const maxRequestBytes = 4 << 10

func main() {
	if err := run(os.Stdin, os.Stdout, dockerprobe.New()); err != nil {
		fmt.Fprintln(os.Stderr, "hc-docker-probe:", err)
		os.Exit(1)
	}
}

func run(in io.Reader, out io.Writer, p *dockerprobe.Probe) error {
	b, err := io.ReadAll(io.LimitReader(in, maxRequestBytes+1))
	if err != nil {
		return err
	}
	if len(b) > maxRequestBytes {
		return fmt.Errorf("request too large")
	}
	req, err := dockerinfo.UnmarshalRequest(b)
	if err != nil {
		return fmt.Errorf("request: %w", err)
	}
	body, err := json.Marshal(p.Run(context.Background(), req))
	if err != nil {
		return err
	}
	_, err = out.Write(append(body, '\n'))
	return err
}
