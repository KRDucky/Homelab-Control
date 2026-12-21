# Application endpoint resolver

Resolve one application per call using a trusted snapshot. This package only
computes links. It never opens sockets, resolves DNS or reads HTTP headers.

~~~go
result := endpointresolver.Resolve(
    endpointresolver.Connection{
        Peer: netip.MustParseAddr("192.168.1.8"),
        Local: netip.MustParseAddr("192.168.1.2"),
    },
    []endpointresolver.Interface{{
        ID: "bond0.20", Kind: "vlan",
        Address: netip.MustParsePrefix("192.168.1.2/24"),
    }},
    []endpointresolver.Endpoint{{
        Network: "bond0.20", Scheme: "https", Path: "/ui/",
        Binding: dockerinfo.Port{IP: "0.0.0.0", Public: 8443, Private: 443, Proto: "tcp"},
    }},
    endpointresolver.Policy{Preference: "automatic"},
)
// Check result.Status == "resolved" before using result.Ranked[0].URL.
// This example produces https://192.168.1.2:8443/ui/.
~~~

## Input boundary

- Peer and Local are the actual socket addresses. Local may be absent.
  TrustedProxies contains exact peer IPs. Only those peers can supply
  ForwardedClient, a single IP from a proxy that strips and replaces incoming
  forwarding headers. Never pass an unsanitized chain. A trusted peer with
  missing or invalid client evidence leaves the context unknown. ViaProxy
  describes ingress independently from the application's proxy.
- Give each interface address a unique ID, including separate IDs for dual
  stack. Preserve host bits in Address. Kind is lan, bond, vlan, loopback,
  tailscale, netbird, zerotier, nebula, wireguard or public. Supply provider
  identity from trusted discovery. Exact local and matching peer evidence
  gives high confidence. A unique peer prefix alone gives medium confidence.
  A single-host overlay prefix can match by exact local destination alone,
  assuming ingress to that address is restricted to the overlay. Omit Local
  when this assumption is unsafe. Overlap without disambiguation, missing
  evidence and stale matches give low confidence.
- Supply one Endpoint per applicable network address. Binding is the
  dockerinfo.Port from the publisher. Explicit wildcards apply only within
  their address family. Missing bind addresses are uncertain in reality and
  rejected here. For a shared VPN namespace, put the same stable, engine-scoped
  owner ID in Gateway and Publisher and supply the gateway's actual mapping.
  The caller must associate the correct service port and resource. Outbound
  VPN selection has no input to ranking.
- For a proxy route leave Binding empty and supply Host (bare IP or ASCII DNS),
  Port and Proxy (traefik, npm, caddy, swag or custom). Network identifies the
  client network served by this route. Mark DNS routes PrivateDNS only with
  explicit evidence of private exposure. Mark any externally published route
  Public, including NAT and public DNS. Public wins over PrivateDNS. Missing
  DNS scope prevents selection. The resolver cannot detect mislabelled DNS,
  NAT, rebinding or firewall rules. Global IP literals conservatively require
  public approval except private, loopback and shared address space.
- Use lowercase http or https. Paths are empty or absolute with ASCII
  unreserved characters and single slash separators. No dot segments,
  credentials, queries, fragments, percent escapes or scoped IPv6.
- Verified means independent fresh evidence for this client and route.
  Default false means configured only. Callers own freshness and must flag
  stale records. No credentials or host discovery are required.

## Policy and results

Allowed is an optional network ID allowlist. Nil permits all eligible networks,
empty denies all. Public routes always require both AllowPublic and custom
with an exact generated URL (default ports omitted). Loopback requires local
context. No override bypasses binding checks.

| Preference | Eligible routes |
| --- | --- |
| automatic or empty | Current network, then verified alternatives with known context |
| same | Current network only |
| proxy | Automatic candidates with proxies ranked first |
| specific | Only the explicitly selected Network |
| custom | Only an exact CustomURL matching a supplied eligible endpoint |
| ask | Automatic candidates for manual choice without selection |

Specific and custom express explicit intent even with unknown context.
Within those rules, prefer current network, verified reachability, HTTPS,
then Traefik. Ties use lexical URL order then input order. Ranked contains
selected and alternative decisions. Excluded contains rejected and uncertain
decisions without clickable URLs. Each decision carries its input Index and
Reason. Status is resolved, ask or unresolved. This is routing advice and
cannot authorize access or establish actual connectivity.

Limits are 256 interface addresses, 256 allowed IDs, 256 trusted peers and
512 endpoints. Oversized requests return unresolved before ranking. Processing
uses bounded scans and a stable sort with no persistent state.

From backend run `go test -race ./internal/endpointresolver` and
`go test -bench . -benchmem ./internal/endpointresolver`.
