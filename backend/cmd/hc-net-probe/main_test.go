// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"homelab-control/backend/internal/netprobe"
)

func TestRunAnswersOneClosedRequest(t *testing.T) {
	var out bytes.Buffer
	none := func([]string) (string, error) { return "", errors.New("none") }
	if err := run(strings.NewReader(`{"version":1}`), &out, none); err != nil {
		t.Fatal(err)
	}
	var res netprobe.Result
	if err := json.Unmarshal(out.Bytes(), &res); err != nil || res.Version != 1 || res.Unavailable == "" {
		t.Fatalf("%s %v", out.Bytes(), err)
	}
	if err := run(strings.NewReader(`{"version":1,"cmd":"flush"}`), &out, none); err == nil {
		t.Fatal("unknown field accepted")
	}
	if err := run(strings.NewReader(strings.Repeat(" ", 5000)), &out, none); err == nil {
		t.Fatal("oversized request accepted")
	}
}
