// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package netinfo

import (
	"errors"
	"os"
	"strings"
	"testing"
)

// testdata/nft-ruleset.{json,txt} are real `nft -j list ruleset` and
// `nft list ruleset` output (nftables 1.1.6) for testdata/nft-ruleset.nft,
// loaded in a private network namespace (unshare -rn).
func TestParseNftJSONReadsTablesChainsAndRules(t *testing.T) {
	b, err := os.ReadFile("testdata/nft-ruleset.json")
	if err != nil {
		t.Fatal(err)
	}
	live, err := ParseNftJSON(b)
	if err != nil {
		t.Fatal(err)
	}
	if !live.Available || live.NftVersion != "1.1.6" || live.Rules != 6 || len(live.Tables) != 2 {
		t.Fatalf("%+v", live)
	}
	filter := live.Tables[0]
	if filter.Family != "inet" || filter.Name != "filter" || len(filter.Chains) != 4 {
		t.Fatalf("%+v", filter)
	}
	in := filter.Chains[0]
	if in.Name != "input" || in.Type != "filter" || in.Hook != "input" || in.Policy != "drop" || in.Priority == nil || *in.Priority != 0 || in.Rules != 4 {
		t.Fatalf("input %+v", in)
	}
	if h := filter.Chains[3]; h.Name != "helper" || h.Hook != "" || h.Policy != "" || h.Priority != nil || h.Rules != 1 {
		t.Fatalf("regular chain %+v", h)
	}
	nat := live.Tables[1]
	if nat.Family != "ip" || nat.Name != "nat" || nat.Chains[0].Hook != "postrouting" || *nat.Chains[0].Priority != 100 || nat.Chains[0].Rules != 1 {
		t.Fatalf("nat %+v", nat)
	}
}

func TestParseNftJSONEmptyAndBroken(t *testing.T) {
	b, _ := os.ReadFile("testdata/nft-empty.json")
	live, err := ParseNftJSON(b)
	if err != nil || !live.Available || len(live.Tables) != 0 || live.Rules != 0 {
		t.Fatalf("%+v %v", live, err)
	}
	for _, bad := range []string{"", "table inet filter {", `{"other":[]}`} {
		if _, err := ParseNftJSON([]byte(bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestLiveFromProbe(t *testing.T) {
	j, _ := os.ReadFile("testdata/nft-ruleset.json")
	txt, _ := os.ReadFile("testdata/nft-ruleset.txt")
	live := LiveFromProbe(NetProbeResult{Version: 1, JSON: string(j), Text: string(txt)}, nil)
	if !live.Available || !strings.Contains(live.Text, `tcp dport 22 accept comment "ssh"`) || live.Truncated {
		t.Fatalf("%+v", live)
	}
	if l := LiveFromProbe(NetProbeResult{}, errors.New("dial unix: no such file")); l.Available || !strings.Contains(l.Reason, "not enabled") {
		t.Fatalf("%+v", l)
	}
	if l := LiveFromProbe(NetProbeResult{Version: 1, Unavailable: "nft (package nftables) is not installed in a trusted location"}, nil); l.Available || !strings.Contains(l.Reason, "nftables") {
		t.Fatalf("%+v", l)
	}
	big := strings.Repeat("é", maxTextBytes)
	if l := LiveFromProbe(NetProbeResult{Version: 1, JSON: string(j), Text: big}, nil); !l.Truncated || len(l.Text) > maxTextBytes || !strings.HasSuffix(l.Text, "é") {
		t.Fatalf("truncated=%v len=%d", l.Truncated, len(l.Text))
	}
	if l := LiveFromProbe(NetProbeResult{Version: 2, JSON: string(j)}, nil); l.Available || !strings.Contains(l.Reason, "protocol version") {
		t.Fatalf("%+v", l)
	}
}

// A ruleset whose nft -j output is over the helper's cap is readable but too
// large to summarize: it is reported as truncated, never as unavailable.
func TestLiveFromProbeReportsAnOversizedRulesetAsTruncated(t *testing.T) {
	j, _ := os.ReadFile("testdata/nft-ruleset.json")
	txt, _ := os.ReadFile("testdata/nft-ruleset.txt")
	// What the helper sends when nft -j passed the cap: no JSON, the flag, and the text.
	l := LiveFromProbe(NetProbeResult{Version: 1, JSONTruncated: true, Truncated: true, Text: string(txt)}, nil)
	if !l.Available || !l.Truncated || len(l.Tables) != 0 || !strings.Contains(l.Text, "chain input") ||
		len(l.Errors) == 0 || !strings.Contains(l.Errors[0], "too large") {
		t.Fatalf("%+v", l)
	}
	// An older helper that still sends cut-off JSON with truncated set is not "unavailable" either.
	l = LiveFromProbe(NetProbeResult{Version: 1, JSON: string(j[:len(j)/2]), Truncated: true, Text: string(txt)}, nil)
	if !l.Available || !l.Truncated || l.Reason != "" {
		t.Fatalf("cut-off JSON: %+v", l)
	}
}
