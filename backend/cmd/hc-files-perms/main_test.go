// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"homelab-control/backend/internal/filesperms"
)

func TestRunScansThroughResolver(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "app"), 0o755); err != nil {
		t.Fatal(err)
	}
	resolve := func(id string) (string, bool) { return root, id == "data" }
	var out bytes.Buffer
	req := `{"version":1,"action":"scan","targets":[{"root":"data","path":"app","dirMode":"0750","recursive":true}]}`
	if err := run(strings.NewReader(req), &out, resolve); err != nil {
		t.Fatal(err)
	}
	var res filesperms.Result
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Targets) != 1 || res.Targets[0].Change != 1 || res.Targets[0].Refused != "" {
		t.Fatalf("%s", out.String())
	}
}

func TestRunRejectsUnknownFieldsAndOversize(t *testing.T) {
	resolve := func(string) (string, bool) { return "", false }
	if err := run(strings.NewReader(`{"version":1,"action":"scan","argv":["chown"]}`), &bytes.Buffer{}, resolve); err == nil {
		t.Fatal("unknown field accepted")
	}
	if err := run(strings.NewReader(strings.Repeat(" ", maxRequestBytes+2)), &bytes.Buffer{}, resolve); err == nil {
		t.Fatal("oversize accepted")
	}
}

func TestRejectTrailingDataBeforeResolution(t *testing.T) {
	const req = `{"version":1,"action":"scan","targets":[{"root":"data","path":"app","dirMode":"0750"}]}`
	for _, suffix := range []string{"{}", "]", "null", "!"} {
		var out bytes.Buffer
		if err := run(strings.NewReader(req+suffix), &out, func(string) (string, bool) { t.Fatal("resolved malformed request"); return "", false }); err == nil || out.Len() != 0 {
			t.Fatal(suffix)
		}
	}
}
