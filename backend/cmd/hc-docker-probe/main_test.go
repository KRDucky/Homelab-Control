// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"homelab-control/backend/internal/dockerinfo"
	"homelab-control/backend/internal/dockerprobe"
)

func TestRunRejectsBadRequests(t *testing.T) {
	p := &dockerprobe.Probe{Root: t.TempDir()}
	for _, in := range []string{"", `{"version":1,"op":"rm"}`, strings.Repeat("x", maxRequestBytes+1)} {
		if err := run(strings.NewReader(in), &bytes.Buffer{}, p); err == nil {
			t.Fatalf("accepted %.40q", in)
		}
	}
}

func TestRunAnswersOneResult(t *testing.T) {
	var out bytes.Buffer
	p := &dockerprobe.Probe{Root: t.TempDir()}
	if err := run(strings.NewReader(`{"version":1,"op":"endpoints"}`), &out, p); err != nil {
		t.Fatal(err)
	}
	var res dockerinfo.ProbeResult
	if err := json.Unmarshal(out.Bytes(), &res); err != nil || res.Version != 1 || len(res.Endpoints) != 1 || res.Endpoints[0].Reachable {
		t.Fatalf("%v %+v", err, res)
	}
}
