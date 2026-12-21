// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package endpointresolver

import (
	"fmt"
	"net/netip"
	"testing"

	"homelab-control/backend/internal/dockerinfo"
)

var addr = netip.MustParseAddr
var prefix = netip.MustParsePrefix

func fixture() (Connection, []Interface, Endpoint) {
	return Connection{Peer: addr("192.168.1.8"), Local: addr("192.168.1.2")}, []Interface{
		{"eth0", "lan", prefix("192.168.1.2/24"), false},
		{"vpn", "tailscale", prefix("100.64.1.2/10"), false},
	}, Endpoint{Network: "eth0", Scheme: "http", Path: "/ui/", Binding: dockerinfo.Port{IP: "0.0.0.0", Public: 8080, Private: 80, Proto: "tcp"}}
}

func TestNetworks(t *testing.T) {
	for _, kind := range []string{"lan", "bond", "vlan", "tailscale", "netbird", "zerotier", "nebula", "wireguard", "loopback", "ipv6"} {
		t.Run(kind, func(t *testing.T) {
			c, is, e := fixture()
			want := "http://192.168.1.2:8080/ui/"
			switch kind {
			case "lan", "bond", "vlan":
				is[0].Kind = kind
			case "loopback":
				is[0] = Interface{"lo", kind, prefix("127.0.0.1/8"), false}
				c.Local, c.Peer = addr("127.0.0.1"), addr("127.0.0.1")
				e.Network, e.Binding.IP = "lo", "127.0.0.1"
				want = "http://127.0.0.1:8080/ui/"
			case "ipv6":
				is[0].Address = prefix("fd12::1/64")
				c.Local, c.Peer = addr("fd12::1"), addr("fd12::2")
				e.Binding.IP = "::"
				want = "http://[fd12::1]:8080/ui/"
			default:
				is[1].Kind = kind
				is = append(is, Interface{"vpn2", "wireguard", prefix("100.64.2.2/10"), false})
				c.Local, c.Peer = addr("100.64.1.2"), addr("100.64.1.3")
				e.Network = "vpn"
				want = "http://100.64.1.2:8080/ui/"
			}
			r := Resolve(c, is, []Endpoint{e}, Policy{})
			if r.Status != "resolved" || r.Context.Confidence != "high" || r.Ranked[0].URL != want || r.Ranked[0].Verified {
				t.Fatal(r)
			}
		})
	}
}

func TestBindings(t *testing.T) {
	for _, tc := range []struct {
		ip    string
		port  int
		owner string
		ok    bool
	}{
		{"192.168.1.2", 443, "gateway", true}, {"0.0.0.0", 8080, "gateway", true},
		{"192.168.1.3", 443, "gateway", false}, {"127.0.0.1", 80, "gateway", false},
		{"::", 80, "gateway", false}, {"", 8080, "gateway", false}, {"0.0.0.0", 0, "gateway", false},
		{"0.0.0.0", 65536, "gateway", false}, {"0.0.0.0", 80, "app", false},
	} {
		c, is, e := fixture()
		e.Gateway, e.Publisher = "gateway", tc.owner
		e.Binding.IP, e.Binding.Public = tc.ip, tc.port
		r := Resolve(c, is, []Endpoint{e}, Policy{})
		if (r.Status == "resolved") != tc.ok {
			t.Fatal(tc, r)
		}
	}
}

func TestForwarding(t *testing.T) {
	c, is, e := fixture()
	c.ForwardedClient = "100.64.2.3"
	r := Resolve(c, is, []Endpoint{e}, Policy{})
	if r.Context.Network != "eth0" || r.Context.ViaProxy {
		t.Fatal(r)
	}
	p := Policy{TrustedProxies: []netip.Addr{c.Peer}}
	e.Network = "vpn"
	r = Resolve(c, is, []Endpoint{e}, p)
	if !r.Context.ViaProxy || r.Status != "resolved" || r.Context.Confidence != "medium" {
		t.Fatal(r)
	}
	for _, bad := range []string{"", "100.64.1.2, 192.168.1.2", "100.64.1.2\r\nHost: evil", "127.0.0.1", "::ffff:100.64.1.2"} {
		c.ForwardedClient = bad
		if r := Resolve(c, is, []Endpoint{e}, p); r.Status != "unresolved" {
			t.Fatal(r)
		}
	}
}

func TestPolicies(t *testing.T) {
	c, is, e := fixture()
	proxy := Endpoint{Network: "eth0", Scheme: "https", Host: "app.home.test", PrivateDNS: true, Port: 443, Proxy: "traefik"}
	vpn := e
	vpn.Network, vpn.Verified = "vpn", true
	for _, tc := range []struct {
		p            Policy
		status       string
		first, count int
	}{
		{Policy{}, "resolved", 1, 3},
		{Policy{Preference: "same"}, "resolved", 1, 2},
		{Policy{Preference: "specific", Network: "vpn"}, "resolved", 2, 1},
		{Policy{Preference: "custom", CustomURL: "http://192.168.1.2:8080/ui/"}, "resolved", 0, 1},
		{Policy{Preference: "ask"}, "ask", 1, 3},
		{Policy{Allowed: []string{}}, "unresolved", 0, 0},
		{Policy{Preference: "specific", Network: "vpn", Allowed: []string{"eth0"}}, "unresolved", 0, 0},
		{Policy{Preference: "custom", CustomURL: "https://unknown.test"}, "unresolved", 0, 0},
	} {
		r := Resolve(c, is, []Endpoint{e, proxy, vpn}, tc.p)
		if r.Status != tc.status || len(r.Ranked) != tc.count || tc.count > 0 && r.Ranked[0].Index != tc.first || len(r.Excluded)+tc.count != 3 {
			t.Fatal(tc, r)
		}
	}
	e.Verified = true
	for _, provider := range []string{"traefik", "npm", "caddy", "swag", "custom"} {
		proxy.Proxy = provider
		r := Resolve(c, is, []Endpoint{e, proxy}, Policy{Preference: "proxy"})
		if r.Status != "resolved" || r.Ranked[0].URL != "https://app.home.test" {
			t.Fatal(r)
		}
	}
	proxy.Public, proxy.Verified = true, true
	p := Policy{AllowPublic: true}
	if r := Resolve(c, is, []Endpoint{proxy}, p); r.Status != "unresolved" {
		t.Fatal(r)
	}
	p.Preference, p.CustomURL = "custom", "https://app.home.test"
	if r := Resolve(c, is, []Endpoint{proxy}, p); r.Status != "resolved" {
		t.Fatal(r)
	}
}

func TestBadInput(t *testing.T) {
	for _, edit := range []func(*Endpoint){
		func(e *Endpoint) { e.Path = "//evil" }, func(e *Endpoint) { e.Path = "/../x" }, func(e *Endpoint) { e.Path = "/%0d%0a" },
		func(e *Endpoint) { e.Scheme = "javascript" }, func(e *Endpoint) { e.Stale = true }, func(e *Endpoint) { e.Network = "missing" },
		func(e *Endpoint) { e.Binding.Proto = "udp" },
	} {
		c, is, e := fixture()
		edit(&e)
		if r := Resolve(c, is, []Endpoint{e}, Policy{}); r.Status != "unresolved" || r.Excluded[0].Reason == "" {
			t.Fatal(r)
		}
	}
	for _, host := range []string{"a@evil.test", "bad\r\nHost:x", "bad:80", "a..b", "127.1", "0x7f000001", "2130706433", "::1", "localhost", "app\\evil"} {
		if validHost(host) {
			t.Fatal(host)
		}
	}
	c, is, e := fixture()
	c.Local = netip.Addr{}
	is = append(is, Interface{"eth1", "lan", prefix("192.168.1.3/24"), false})
	for _, inventory := range [][]Interface{nil, is, is[:1]} {
		if len(inventory) == 1 {
			inventory[0].Stale = true
		}
		if r := Resolve(c, inventory, []Endpoint{e}, Policy{}); r.Status != "unresolved" {
			t.Fatal(r)
		}
	}
}

func ExampleResolve() {
	c, is, e := fixture()
	r := Resolve(c, is, []Endpoint{e}, Policy{})
	fmt.Println(r.Status, r.Ranked[0].URL)
	// Output: resolved http://192.168.1.2:8080/ui/
}

func BenchmarkResolve(b *testing.B) {
	c, is, e := fixture()
	for _, n := range []int{1, 16, 512} {
		es := make([]Endpoint, n)
		for j := range es {
			es[j] = e
			es[j].Binding.Public += n - j
		}
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				Resolve(c, is, es, Policy{})
			}
		})
	}
}

func TestConservativeRouting(t *testing.T) {
	c, is, e := fixture()
	proxy := Endpoint{Network: "eth0", Proxy: "custom", Host: "203.0.113.1", Port: 443, Scheme: "https", Verified: true}
	for _, p := range []Policy{{}, {Preference: "proxy", AllowPublic: true}, {Preference: "custom", CustomURL: "https://203.0.113.1"}} {
		if r := Resolve(c, is, []Endpoint{proxy}, p); r.Status != "unresolved" {
			t.Fatal(r)
		}
	}
	is = append(is, Interface{"lo", "loopback", prefix("127.0.0.1/8"), false})
	e.Network, e.Binding.IP = "lo", "127.0.0.1"
	if r := Resolve(c, is, []Endpoint{e}, Policy{Preference: "specific", Network: "lo"}); r.Status != "unresolved" {
		t.Fatal(r)
	}
	e.Network, e.Binding.IP = "vpn", "100.64.1.2"
	is[1].Address = prefix("100.64.1.2/32")
	c.Local, c.Peer = addr("100.64.1.2"), addr("100.64.2.2")
	if r := Resolve(c, is, []Endpoint{e}, Policy{}); r.Status != "resolved" {
		t.Fatal(r)
	}
	if r := Resolve(Connection{}, is, []Endpoint{e}, Policy{}); r.Status != "unresolved" {
		t.Fatal(r)
	}
	if r := Resolve(c, is, make([]Endpoint, 513), Policy{}); r.Status != "unresolved" {
		t.Fatal(r)
	}
}

func TestStableOrder(t *testing.T) {
	c, is, e := fixture()
	other := e
	other.Path = "/a"
	for _, es := range [][]Endpoint{{e, other}, {other, e}} {
		r := Resolve(c, is, es, Policy{})
		if r.Status != "resolved" || r.Ranked[0].URL != "http://192.168.1.2:8080/a" {
			t.Fatal(r)
		}
	}
}

func TestMissingDNSExposure(t *testing.T) {
	c, is, _ := fixture()
	e := Endpoint{Network: "eth0", Proxy: "traefik", Scheme: "https", Host: "app.example.org", Port: 443}
	r := Resolve(c, is, []Endpoint{e}, Policy{})
	if r.Status != "unresolved" || r.Excluded[0].Status != "uncertain" {
		t.Fatal(r)
	}
}
