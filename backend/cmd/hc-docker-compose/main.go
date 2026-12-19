// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

// Command hc-docker-compose is the M12-2 Compose write helper (ADR 0008
// Amendment 23, Proposed). It reads one composeinfo.Request from stdin and
// writes one composeinfo.Result to stdout. It is socket-activated for the
// broker's docker.project.* ops: it resolves the project afresh on every
// call, refuses writes on projects HomeControl does not own or has not
// adopted, and runs only the closed docker compose argv templates.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"homelab-control/backend/internal/composeexec"
	"homelab-control/backend/internal/composeinfo"
)

func main() {
	if err := serve(os.Stdin, os.Stdout, composeexec.New()); err != nil {
		fmt.Fprintln(os.Stderr, "hc-docker-compose:", err)
		os.Exit(1)
	}
}

func serve(in io.Reader, out io.Writer, h *composeexec.Helper) error {
	b, err := io.ReadAll(io.LimitReader(in, composeinfo.MaxRequestBytes+1))
	if err != nil {
		return err
	}
	if len(b) > composeinfo.MaxRequestBytes {
		return errors.New("request too large")
	}
	var res composeinfo.Result
	req, err := composeinfo.UnmarshalRequest(b)
	if err != nil {
		// Answer with a refusal so the broker can tell the operator why.
		res = composeinfo.Result{Version: composeinfo.ProtocolVersion, Refused: "the request was refused: " + err.Error()}
	} else {
		res = h.Handle(context.Background(), req)
	}
	body, err := json.Marshal(res)
	if err != nil {
		return err
	}
	_, err = out.Write(append(body, '\n'))
	return err
}
