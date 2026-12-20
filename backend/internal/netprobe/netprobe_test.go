// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package netprobe

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeNft writes a script that logs its argv and prints out for -j and text otherwise.
func fakeNft(t *testing.T, script string) (func([]string) (string, error), string) {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "argv.log")
	bin := filepath.Join(dir, "nft")
	body := "#!/bin/sh\necho \"$*\" >> " + log + "\n" + script + "\n"
	if err := os.WriteFile(bin, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return func(c []string) (string, error) {
		if len(c) == 0 || c[0] != "/usr/sbin/nft" {
			t.Errorf("candidates %v", c)
		}
		return bin, nil
	}, log
}

func TestRunUsesTheTwoFixedCommands(t *testing.T) {
	lookup, log := fakeNft(t, `if [ "$1" = -j ]; then echo '{"nftables":[]}'; else echo 'table inet filter {'; fi`)
	res := Run(context.Background(), lookup)
	if res.Unavailable != "" || res.Version != ProtocolVersion || strings.TrimSpace(res.JSON) != `{"nftables":[]}` || !strings.HasPrefix(res.Text, "table inet filter") {
		t.Fatalf("%+v", res)
	}
	b, _ := os.ReadFile(log)
	if string(b) != "-j list ruleset\nlist ruleset\n" {
		t.Fatalf("argv %q", b)
	}
}

func TestRunReportsUnavailableAndFailure(t *testing.T) {
	res := Run(context.Background(), func([]string) (string, error) { return "", errors.New("none") })
	if !strings.Contains(res.Unavailable, "not installed") || res.JSON != "" {
		t.Fatalf("%+v", res)
	}
	lookup, _ := fakeNft(t, `echo "Operation not permitted (you must be root)" >&2; exit 1`)
	res = Run(context.Background(), lookup)
	if !strings.Contains(res.Unavailable, "Operation not permitted") {
		t.Fatalf("%+v", res)
	}
}

func TestRunMarksLargeOutputTruncated(t *testing.T) {
	lookup, _ := fakeNft(t, `head -c 1100000 /dev/zero | tr '\0' 'x'`)
	res := Run(context.Background(), lookup)
	if !res.Truncated || !res.JSONTruncated || res.JSON != "" || len(res.Text) != MaxOutput {
		t.Fatalf("truncated=%v jsonTruncated=%v json=%d text=%d", res.Truncated, res.JSONTruncated, len(res.JSON), len(res.Text))
	}
}

func TestUnmarshalRequestIsClosed(t *testing.T) {
	if _, err := UnmarshalRequest([]byte(`{"version":1}`)); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{`{"version":2}`, `{"version":1,"args":["flush","ruleset"]}`, `[]`, ``} {
		if _, err := UnmarshalRequest([]byte(bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

// Cut-off JSON cannot be parsed, so the helper sends none and says so.
func TestRunNeverSendsPartialJSON(t *testing.T) {
	lookup, _ := fakeNft(t, `if [ "$1" = -j ]; then head -c 1100000 /dev/zero | tr '\0' 'x'; else echo 'table inet filter {'; fi`)
	res := Run(context.Background(), lookup)
	if res.JSON != "" || !res.JSONTruncated || !res.Truncated || !strings.HasPrefix(res.Text, "table inet filter") {
		t.Fatalf("json=%d jsonTruncated=%v truncated=%v text=%q", len(res.JSON), res.JSONTruncated, res.Truncated, res.Text)
	}
}
