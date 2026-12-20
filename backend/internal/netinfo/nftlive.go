// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package netinfo

import (
	"encoding/json"
	"fmt"
	"strings"
)

// NetProbeVersion is the broker <-> hc-net-probe protocol version.
const NetProbeVersion = 1

// NetProbeRequest is the closed hc-net-probe request: only the version.
type NetProbeRequest struct {
	Version int `json:"version"`
}

// NetProbeResult carries nft's two outputs as the tool printed them.
type NetProbeResult struct {
	Version int `json:"version"`
	// Unavailable is set when nft could not be found or run; the outputs are then empty.
	Unavailable string `json:"unavailable,omitempty"`
	JSON        string `json:"json,omitempty"`
	Text        string `json:"text,omitempty"`
	Truncated   bool   `json:"truncated,omitempty"`
	// JSONTruncated: nft -j output passed the cap, so JSON is empty (cut-off
	// JSON cannot be parsed). Text is still sent, cut at its own cap.
	JSONTruncated bool     `json:"jsonTruncated,omitempty"`
	Errors        []string `json:"errors,omitempty"`
}

// LiveRuleset is the kernel's current nftables ruleset as `nft` reports it.
// On Debian and Ubuntu, ufw, firewalld and iptables (iptables-nft) all keep
// their rules in nftables, so this is the live state of whichever backend is
// active. Rules made with iptables-legacy are not in it.
type LiveRuleset struct {
	Available bool `json:"available"`
	// Reason says why Available is false.
	Reason     string      `json:"reason,omitempty"`
	Source     string      `json:"source"`
	NftVersion string      `json:"nftVersion,omitempty"`
	Tables     []LiveTable `json:"tables"`
	Rules      int         `json:"rules"`
	// Text is nft's own rendering (`nft list ruleset`), shown as printed.
	Text      string   `json:"text"`
	Truncated bool     `json:"truncated"`
	Errors    []string `json:"errors"`
}

// LiveTable is one nftables table.
type LiveTable struct {
	Family string      `json:"family"`
	Name   string      `json:"name"`
	Chains []LiveChain `json:"chains"`
}

// LiveChain is one chain. A base chain has Type, Hook and Policy; a regular
// chain (a jump target) has none of them.
type LiveChain struct {
	Name     string `json:"name"`
	Type     string `json:"type,omitempty"`
	Hook     string `json:"hook,omitempty"`
	Priority *int   `json:"priority,omitempty"`
	Policy   string `json:"policy,omitempty"`
	Rules    int    `json:"rules"`
}

const (
	liveSource    = "live kernel ruleset (nft list ruleset)"
	maxLiveTables = 256
	maxLiveChains = 2048
	maxTextBytes  = 256 << 10
)

// nftObject is one element of the "nftables" array: exactly one of these keys.
type nftObject struct {
	Metainfo *struct {
		Version string `json:"version"`
	} `json:"metainfo"`
	Table *struct {
		Family string `json:"family"`
		Name   string `json:"name"`
	} `json:"table"`
	Chain *struct {
		Family string `json:"family"`
		Table  string `json:"table"`
		Name   string `json:"name"`
		Type   string `json:"type"`
		Hook   string `json:"hook"`
		Prio   *int   `json:"prio"`
		Policy string `json:"policy"`
	} `json:"chain"`
	Rule *struct {
		Family string `json:"family"`
		Table  string `json:"table"`
		Chain  string `json:"chain"`
	} `json:"rule"`
}

// ParseNftJSON reads `nft -j list ruleset` (libnftables JSON schema 1).
// Sets, maps, flowtables and other objects are not listed; their rules are.
func ParseNftJSON(b []byte) (LiveRuleset, error) {
	var doc struct {
		Nftables []nftObject `json:"nftables"`
	}
	if err := json.Unmarshal(b, &doc); err != nil || doc.Nftables == nil {
		return LiveRuleset{}, fmt.Errorf("nft JSON output could not be read")
	}
	out := LiveRuleset{Available: true, Source: liveSource, Tables: []LiveTable{}, Errors: []string{}}
	type key struct{ family, table string }
	tables := map[key]int{}
	chains := map[[3]string][2]int{} // chain -> {table index, chain index}
	chainCount := 0
	for _, o := range doc.Nftables {
		switch {
		case o.Metainfo != nil:
			out.NftVersion = cleanText(o.Metainfo.Version, 32)
		case o.Table != nil:
			if len(out.Tables) >= maxLiveTables {
				out.Truncated = true
				continue
			}
			tables[key{o.Table.Family, o.Table.Name}] = len(out.Tables)
			out.Tables = append(out.Tables, LiveTable{Family: cleanText(o.Table.Family, 16), Name: cleanText(o.Table.Name, 128), Chains: []LiveChain{}})
		case o.Chain != nil:
			ti, ok := tables[key{o.Chain.Family, o.Chain.Table}]
			if !ok || chainCount >= maxLiveChains {
				out.Truncated = out.Truncated || ok
				continue
			}
			chainCount++
			t := &out.Tables[ti]
			chains[[3]string{o.Chain.Family, o.Chain.Table, o.Chain.Name}] = [2]int{ti, len(t.Chains)}
			t.Chains = append(t.Chains, LiveChain{Name: cleanText(o.Chain.Name, 128), Type: cleanText(o.Chain.Type, 16),
				Hook: cleanText(o.Chain.Hook, 16), Priority: o.Chain.Prio, Policy: cleanText(o.Chain.Policy, 16)})
		case o.Rule != nil:
			out.Rules++
			if ci, ok := chains[[3]string{o.Rule.Family, o.Rule.Table, o.Rule.Chain}]; ok {
				out.Tables[ci[0]].Chains[ci[1]].Rules++
			}
		}
	}
	return out, nil
}

// LiveFromProbe turns the helper's answer into the API view. probeErr is a
// failure to reach the helper at all.
func LiveFromProbe(res NetProbeResult, probeErr error) *LiveRuleset {
	jsonOut, text, unavailable, truncated, errs := res.JSON, res.Text, res.Unavailable, res.Truncated, res.Errors
	none := func(reason string) *LiveRuleset {
		return &LiveRuleset{Reason: reason, Source: liveSource, Tables: []LiveTable{}, Errors: []string{}}
	}
	switch {
	case probeErr == nil && res.Version != NetProbeVersion:
		return none("the live ruleset helper answered with an unsupported protocol version")
	case probeErr != nil:
		return none("the live ruleset helper (homelab-control-net-probe.socket) is not enabled or did not answer")
	case unavailable != "":
		return none(cleanText(unavailable, 300))
	}
	// nft -j output over the helper's cap was read but cannot be summarized:
	// truncated, not unavailable. An older helper sent it cut off instead.
	oversized := LiveRuleset{Available: true, Source: liveSource, Tables: []LiveTable{}, Truncated: true,
		Errors: []string{"the ruleset is too large to summarize (nft -j output is over 1 MiB); only the start of nft's text is shown"}}
	live, err := ParseNftJSON([]byte(jsonOut))
	switch {
	case res.JSONTruncated, err != nil && truncated:
		live = oversized
	case err != nil:
		return none(err.Error())
	}
	if len(text) > maxTextBytes {
		text, truncated = strings.ToValidUTF8(text[:maxTextBytes], ""), true
	}
	live.Text = text
	live.Truncated = live.Truncated || truncated
	for _, e := range errs {
		live.Errors = append(live.Errors, cleanText(e, 300))
	}
	return &live
}
