// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

// Package endpointresolver ranks supplied application routes without performing I/O.
package endpointresolver

import (
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"homelab-control/backend/internal/dockerinfo"
)

type Interface struct {
	ID, Kind string
	Address  netip.Prefix
	Stale    bool
}

type Connection struct {
	Peer, Local     netip.Addr
	ForwardedClient string
}

type Policy struct {
	Preference, Network, CustomURL string
	Allowed                        []string
	TrustedProxies                 []netip.Addr
	AllowPublic                    bool
}

type Endpoint struct {
	Network, Scheme, Path string
	// Direct routes use a published TCP mapping. Proxy routes use Host and Port.
	Binding     dockerinfo.Port
	Proxy, Host string
	Port        int
	// Gateway is the shared namespace owner. Publisher owns Binding.
	Gateway, Publisher      string
	PrivateDNS              bool
	Public, Stale, Verified bool
}

type Context struct {
	Network, Kind, Confidence, Reason string
	ViaProxy                          bool
}

type Decision struct {
	Index               int
	URL, Status, Reason string
	Verified            bool
}

type Result struct {
	Context          Context
	Status, Reason   string
	Ranked, Excluded []Decision
}

var (
	identifier  = regexp.MustCompile("^[a-zA-Z0-9_.:-]{1,128}$")
	hostname    = regexp.MustCompile("^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$")
	pathPattern = regexp.MustCompile("^/[a-zA-Z0-9._~/-]*$")
)

func validIP(a netip.Addr) bool {
	return a.Zone() == "" && !a.Is4In6() && (a.IsGlobalUnicast() || a.IsLoopback())
}

func validInterface(i Interface) bool {
	a := i.Address.Addr()
	if !identifier.MatchString(i.ID) || !validIP(a) || i.Address.Bits() <= 0 {
		return false
	}
	switch i.Kind {
	case "loopback":
		return a.IsLoopback()
	case "lan", "vlan", "bond", "tailscale", "netbird", "zerotier", "nebula", "wireguard", "public":
		return !a.IsLoopback()
	}
	return false
}

func classify(c Connection, inventory []Interface, p Policy) Context {
	ctx := Context{Kind: "unknown", Confidence: "low", Reason: "missing or invalid connection evidence"}
	if !validIP(c.Peer) {
		return ctx
	}
	peer := c.Peer
	ctx.ViaProxy = slices.Contains(p.TrustedProxies, peer)
	if ctx.ViaProxy {
		if len(c.ForwardedClient) > 45 {
			return ctx
		}
		var err error
		peer, err = netip.ParseAddr(c.ForwardedClient)
		if err != nil || !validIP(peer) || peer.IsLoopback() {
			ctx.Reason = "trusted proxy requires one valid client address"
			return ctx
		}
	} else if c.Local.IsValid() && (!validIP(c.Local) || c.Local.Is4() != peer.Is4()) {
		return ctx
	}
	for _, i := range inventory {
		if !validInterface(i) || peer.IsLoopback() != i.Address.Addr().IsLoopback() {
			continue
		}
		exact := !ctx.ViaProxy && c.Local.IsValid()
		if exact && i.Address.Addr() != c.Local {
			continue
		}
		// Point-to-point overlays often advertise a single host address.
		overlay := false
		switch i.Kind {
		case "tailscale", "netbird", "zerotier", "nebula", "wireguard":
			overlay = true
		}
		if !i.Address.Contains(peer) && !(exact && overlay && i.Address.Bits() == peer.BitLen()) {
			continue
		}
		if ctx.Network != "" || i.Stale {
			return Context{Kind: "unknown", Confidence: "low", ViaProxy: ctx.ViaProxy, Reason: "ambiguous or stale interface evidence"}
		}
		ctx.Network, ctx.Kind = i.ID, i.Kind
		ctx.Confidence, ctx.Reason = "medium", "unique client prefix match"
		if exact {
			ctx.Confidence, ctx.Reason = "high", "local address and client match interface"
		}
	}
	return ctx
}

func validHost(h string) bool {
	if len(h) == 0 || len(h) > 253 {
		return false
	}
	if a, err := netip.ParseAddr(h); err == nil {
		return validIP(a) && !a.IsLoopback()
	}
	labels := strings.Split(strings.ToLower(h), ".")
	last := labels[len(labels)-1]
	if last == "localhost" || strings.HasPrefix(last, "0x") || strings.Trim(last, "0123456789") == "" {
		return false
	}
	for _, l := range labels {
		if !hostname.MatchString(l) {
			return false
		}
	}
	return true
}

func route(e Endpoint, i Interface) (string, string) {
	if e.Scheme != "http" && e.Scheme != "https" {
		return "", "unsupported scheme"
	}
	if len(e.Path) > 2048 || e.Path != "" && (!pathPattern.MatchString(e.Path) || strings.Contains(e.Path, "//") || strings.Contains(e.Path+"/", "/../") || strings.Contains(e.Path+"/", "/./")) {
		return "", "unsafe path"
	}
	host, port := e.Host, e.Port
	if e.Proxy != "" {
		switch e.Proxy {
		case "traefik", "npm", "caddy", "swag", "custom":
		default:
			return "", "unsupported proxy"
		}
		if e.Binding != (dockerinfo.Port{}) || !validHost(host) || i.Kind == "loopback" {
			return "", "invalid proxy authority or conflicting binding"
		}
	} else {
		b := e.Binding
		if host != "" || port != 0 || b.Proto != "tcp" || b.Private < 1 || b.Private > 65535 {
			return "", "invalid direct TCP mapping"
		}
		if e.Gateway != "" && (!identifier.MatchString(e.Gateway) || e.Publisher != e.Gateway) {
			return "", "shared namespace requires gateway publication"
		}
		a := i.Address.Addr()
		if len(b.IP) > 45 {
			return "", "invalid bind address"
		}
		ip, err := netip.ParseAddr(b.IP)
		if err != nil || ip.Zone() != "" || ip.Is4In6() || ip.Is4() != a.Is4() || !ip.IsUnspecified() && ip != a {
			return "", "binding missing or excludes interface"
		}
		host, port = a.String(), b.Public
	}
	if port < 1 || port > 65535 {
		return "", "missing or invalid published port"
	}
	authority := net.JoinHostPort(host, strconv.Itoa(port))
	if e.Scheme == "https" && port == 443 || e.Scheme == "http" && port == 80 {
		authority = host
		if strings.Contains(host, ":") {
			authority = "[" + host + "]"
		}
	}
	return (&url.URL{Scheme: e.Scheme, Host: authority, Path: e.Path}).String(), ""
}

var sharedSpace = netip.MustParsePrefix("100.64.0.0/10")

// Treat globally scoped literals conservatively even when inventory omits Public.
// Shared address space conveys no information about the VPN provider.
func publicLiteral(a netip.Addr) bool {
	return a.IsGlobalUnicast() && !a.IsPrivate() && !sharedSpace.Contains(a)
}

func evaluate(e Endpoint, ctx Context, inventory []Interface, p Policy) Decision {
	d := Decision{Status: "rejected"}
	var iface Interface
	for _, i := range inventory {
		if i.ID != e.Network {
			continue
		}
		if iface.ID != "" || !validInterface(i) || i.Stale {
			d.Status, d.Reason = "uncertain", "ambiguous, stale or invalid network"
			return d
		}
		iface = i
	}
	if iface.ID == "" || e.Stale {
		d.Status, d.Reason = "uncertain", "missing network or stale endpoint"
		return d
	}
	if p.Allowed != nil && !slices.Contains(p.Allowed, e.Network) {
		d.Reason = "network denied by policy"
		return d
	}
	target := iface.Address.Addr()
	if e.Proxy != "" && len(e.Host) <= 253 {
		target, _ = netip.ParseAddr(e.Host)
		if !target.IsValid() && !e.PrivateDNS && !e.Public {
			d.Status, d.Reason = "uncertain", "DNS exposure unspecified"
			return d
		}
	}
	if (e.Public || iface.Kind == "public" || publicLiteral(target)) && (!p.AllowPublic || p.Preference != "custom") {
		d.Reason = "public access requires explicit custom URL and permission"
		return d
	}
	if iface.Kind == "loopback" && ctx.Kind != "loopback" {
		d.Reason = "loopback requires local client"
		return d
	}
	u, why := route(e, iface)
	if why != "" {
		d.Reason = why
		return d
	}
	same := ctx.Network == e.Network
	switch p.Preference {
	case "custom":
		if u != p.CustomURL {
			d.Reason = "does not match override"
			return d
		}
		d.Reason = "exact administrator override"
	case "specific":
		if p.Network != e.Network {
			d.Reason = "outside requested network"
			return d
		}
		d.Reason = "requested network"
	case "", "automatic", "same", "proxy", "ask":
		if !same {
			if p.Preference != "same" && e.Verified && ctx.Network != "" {
				d.Reason = "verified alternate network"
			} else {
				d.Status, d.Reason = "uncertain", "no matching client network"
				return d
			}
		} else {
			d.Reason = "matches client network"
		}
	default:
		d.Reason = "unknown routing preference"
		return d
	}
	d.URL, d.Status, d.Verified = u, "alternative", e.Verified
	if e.Proxy != "" && p.Preference == "proxy" {
		d.Reason += "; preferred proxy"
	}
	return d
}

// Resolve evaluates one application's endpoints. Ranked[0] is selected only
// when Status is "resolved". Index refers to the original endpoint slice.
func Resolve(c Connection, inventory []Interface, endpoints []Endpoint, p Policy) Result {
	r := Result{Status: "unresolved", Reason: "input limit exceeded"}
	if len(inventory) > 256 || len(endpoints) > 512 || len(p.Allowed) > 256 || len(p.TrustedProxies) > 256 {
		return r
	}
	r.Context = classify(c, inventory, p)
	score := func(d Decision) int {
		e := endpoints[d.Index]
		n := 0
		if e.Network == r.Context.Network {
			n += 8
		}
		if e.Proxy != "" && p.Preference == "proxy" {
			n += 16
		}
		if d.Verified {
			n += 4
		}
		if e.Scheme == "https" {
			n += 2
		}
		if e.Proxy == "traefik" {
			n++
		}
		return n
	}
	for j, e := range endpoints {
		d := evaluate(e, r.Context, inventory, p)
		d.Index = j
		if d.URL == "" {
			r.Excluded = append(r.Excluded, d)
		} else {
			r.Ranked = append(r.Ranked, d)
		}
	}
	slices.SortStableFunc(r.Ranked, func(a, b Decision) int {
		if delta := score(b) - score(a); delta != 0 {
			return delta
		}
		return strings.Compare(a.URL, b.URL)
	})
	r.Reason = "no eligible endpoint"
	if len(r.Ranked) > 0 {
		if p.Preference == "ask" {
			r.Status, r.Reason = "ask", "administrator choice required"
		} else {
			r.Status, r.Reason = "resolved", "highest ranked eligible route"
			r.Ranked[0].Status = "selected"
		}
	}
	return r
}
