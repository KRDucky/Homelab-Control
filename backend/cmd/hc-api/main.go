// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

// Command hc-api is the unprivileged Homelab Control API and UI server.
//
// It must not run as root (see docs/adr/0001-privilege-boundary.md). In M0 it
// serves only read-only data that an unprivileged user can observe.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"homelab-control/backend/internal/api"
	"homelab-control/backend/internal/audit"
	"homelab-control/backend/internal/broker/proto"
	"homelab-control/backend/internal/brokerclient"
	"homelab-control/backend/internal/composediscovery"
	"homelab-control/backend/internal/containeridentity"
	"homelab-control/backend/internal/dockerbroker"
	"homelab-control/backend/internal/filesinfo"
	"homelab-control/backend/internal/hostinfo"
	"homelab-control/backend/internal/hwinfo"
	"homelab-control/backend/internal/mergerfsinfo"
	"homelab-control/backend/internal/modules"
	"homelab-control/backend/internal/platform"
	"homelab-control/backend/internal/platform/composeadapter"
	"homelab-control/backend/internal/platform/kubernetes"
	"homelab-control/backend/internal/platform/podman"
	"homelab-control/backend/internal/state"
	"homelab-control/backend/internal/traefikclient"
	"homelab-control/backend/internal/webui"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:9180", "listen address")
	auditFile := flag.String("audit-log", "/var/log/homelab-control/audit.jsonl", "audit log path (JSON Lines); only used with -state-db=\"\"")
	stateDB := flag.String("state-db", "/var/lib/homelab-control/state.db", "state database (sessions, audit trail); empty = in-memory sessions and the -audit-log file")
	tlsCert := flag.String("tls-cert", "", "TLS certificate (PEM)")
	tlsKey := flag.String("tls-key", "", "TLS private key (PEM)")
	behindTLSProxy := flag.Bool("behind-tls-proxy", false, "TLS is terminated by a trusted reverse proxy on this host; sets Secure cookies")
	metadataSocket := flag.String("docker-metadata-socket", "", "fixed private metadata broker Unix socket; default disabled")
	metadataToken := flag.String("docker-metadata-token-file", "", "private metadata service credential; never browser-visible")
	metadataUID := flag.Uint("docker-metadata-server-uid", 0, "expected server UID in CORE's user namespace (host UID 1000 maps to 0)")
	metadataRouting := flag.String("docker-metadata-routing-config", "", "read-only administrator-approved preview context JSON")
	composeFixture := flag.Bool("compose-discovery-fixture", false, "development-only demonstration Compose metadata; no Docker access")
	platformFixtures := flag.Bool("platform-fixtures", false, "development-only labeled Podman and K3s demonstration platforms; no runtime access")
	identityConfig := flag.String("container-identity-config", "", "optional private JSON with per-platform container identity defaults, ID maps, group tables and roles")
	devHTTP := flag.Bool("dev-insecure-http", false, "allow plain HTTP; only permitted on loopback addresses")
	devEtc := flag.String("dev-etc-dir", "", "test only: read passwd and group from this directory for the administrator re-check (needs -dev-insecure-http on loopback)")
	origins := flag.String("allowed-origins", "", "comma-separated extra origins allowed for unsafe requests")
	// The Legacy Webmin link was removed. The flag is still accepted, so an
	// existing /etc/default/hc-api that sets it does not stop hc-api starting.
	legacyURL := flag.String("legacy-url", "", "ignored; the Legacy Webmin link was removed")
	// Kept so an hc-api.env (a conffile) edited for an earlier release still
	// starts after the upgrade (ADR 0018).
	usersFile := flag.String("users-file", "", "ignored; sign-in uses system accounts (ADR 0018)")
	oidcConfig := flag.String("oidc-config", "", "ignored; single sign-on was removed (ADR 0018)")
	rateLimitBurst := flag.Int("rate-limit-burst", 30, "authenticated per-user token-bucket burst (requests allowed in a burst)")
	rateLimitRefill := flag.Duration("rate-limit-refill", 2*time.Second, "authenticated per-user token-bucket refill interval (one token per interval)")
	brokerSocket := flag.String("broker-socket", proto.DefaultSocket, "privileged broker socket (required: sign-in is checked by the broker)")
	allowRoot := flag.Bool("i-understand-running-as-root-is-unsupported", false, "permit running as root (development containers only)")
	modulesFile := flag.String("modules-config", modules.DefaultPath, "administrator's module setting (root-owned; missing = all modules enabled)")
	filesFile := flag.String("files-config", filesinfo.DefaultPath, "allow-listed file-manager roots (root-owned; missing/empty = no browse)")
	snapraidConfig := flag.String("snapraid-config", mergerfsinfo.DefaultSnapRAIDPath, "snapraid.conf path for the read-only MergerFS page (missing = SnapRAID not present)")
	traefikOrigin := flag.String("traefik-helper-origin", "", "fixed private Traefik extension origin; empty disables integration")
	traefikTokenFile := flag.String("traefik-helper-token-file", "", "private extension token file; never returned to browser")
	traefikDynamicDir := flag.String("traefik-dynamic-dir", "", "administrator Traefik file-provider directory for CORE-generated YAML; empty disables file apply")
	composeApplyDir := flag.String("compose-apply-dir", "", "allowlisted directory of Compose files for Traefik label apply; empty disables compose-label apply")
	traefikSetupDir := flag.String("traefik-setup-dir", "", "allowlisted directory for official Traefik easy-setup compose; empty disables easy-setup writes")
	arcaneURL := flag.String("arcane-url", "", "optional Arcane manager API base URL; empty derives from a detected host-published 3552 port")
	arcaneEnv := flag.String("arcane-env", "0", "Arcane environment id for compose-label apply (default 0)")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Println(api.Version)
		return
	}
	if os.Geteuid() == 0 && !*allowRoot {
		log.Fatal("refusing to run as root: hc-api is unprivileged by design (ADR 0001)")
	}
	useTLS := *tlsCert != "" || *tlsKey != ""
	if useTLS && (*tlsCert == "" || *tlsKey == "") {
		log.Fatal("both -tls-cert and -tls-key are required")
	}
	if !useTLS && !*behindTLSProxy {
		if !*devHTTP {
			log.Fatal("no TLS configured: pass -tls-cert/-tls-key, -behind-tls-proxy, or -dev-insecure-http (loopback only)")
		}
		if !isLoopback(*listen) {
			log.Fatal("-dev-insecure-http is only permitted on loopback listen addresses")
		}
	}
	if *behindTLSProxy && !isLoopback(*listen) {
		log.Fatal("-behind-tls-proxy requires a loopback listen address so the proxy is the only client")
	}

	if *usersFile != "" {
		log.Print("-users-file is ignored: sign-in uses system accounts in the sudo group (ADR 0018); delete it from HC_API_ARGS")
	}
	if *oidcConfig != "" {
		log.Print("-oidc-config is ignored: single sign-on was removed (ADR 0018); delete it from HC_API_ARGS")
	}
	if *legacyURL != "" {
		log.Print("-legacy-url is ignored: the Legacy Webmin link was removed; delete it from HC_API_ARGS")
	}
	if *rateLimitBurst < 1 {
		log.Fatal("-rate-limit-burst must be at least 1")
	}
	if *rateLimitRefill <= 0 {
		log.Fatal("-rate-limit-refill must be positive")
	}
	if *brokerSocket == "" {
		// ADR 0018: passwords are checked only by the broker.
		log.Fatal("-broker-socket is required: sign-in uses system accounts checked by the broker")
	}
	brokerClient := brokerclient.New(*brokerSocket)
	var (
		al     *audit.Logger
		db     *state.DB
		logRef string
		err    error
	)
	if *stateDB != "" {
		db, err = state.Open(*stateDB)
		if err != nil {
			log.Fatalf("state database: %v", err)
		}
		defer db.Close()
		// ADR 0018: sessions of the earlier app-only accounts end once.
		if n, err := db.EndPreSystemAccountSessions(context.Background()); err != nil {
			log.Fatalf("state database: %v", err)
		} else if n > 0 {
			log.Printf("ended %d session(s) from before system-account sign-in (ADR 0018); sign in again with a system account", n)
		}
		if db.Backup != "" {
			log.Printf("state database migrated to schema %d; previous copy kept at %s", state.SchemaVersion(), db.Backup)
		}
		flag.Visit(func(f *flag.Flag) {
			if f.Name == "audit-log" {
				log.Printf("note: -audit-log is ignored; the audit trail is in %s", *stateDB)
			}
		})
		al, err = audit.OpenStore(db.Audit())
		logRef = db.Path()
	} else {
		log.Print("warning: no state database: sessions end on restart; audit goes to " + *auditFile)
		al, err = audit.Open(*auditFile)
		logRef = *auditFile
	}
	if err != nil {
		log.Fatalf("audit log: %v", err)
	}
	// Checkpoints go to the journal (stderr); see docs/security/AUDIT-LOG.md.
	al.Checkpoint = func(seq uint64, hash string) {
		log.Printf("audit checkpoint log=%s seq=%d hash=%s", logRef, seq, hash)
	}
	al.EmitCheckpoint()
	defer al.Close()

	var extra []string
	for _, o := range strings.Split(*origins, ",") {
		if o = strings.TrimSpace(o); o != "" {
			extra = append(extra, o)
		}
	}
	etcDir := "/etc"
	if *devEtc != "" {
		if !*devHTTP || !isLoopback(*listen) {
			log.Fatal("-dev-etc-dir requires loopback development HTTP mode")
		}
		etcDir = *devEtc
	}
	users := api.NewSystemAccounts(brokerClient, etcDir)
	srv := api.New(api.Config{SecureCookies: useTLS || *behindTLSProxy, AllowedOrigins: extra,
		RateLimitBurst: *rateLimitBurst, RateLimitRefill: *rateLimitRefill},
		users, al, hostinfo.NewCollector(), webui.FS()).
		WithHardware(hwinfo.New())
	if db != nil {
		srv.WithSessionStore(db.Sessions()).WithAuditPager(db.Audit()).WithStorageSnapshots(db.StorageSnapshots()).WithLayouts(db.Layouts()).WithPresets(db.Settings())
	}
	if *traefikOrigin != "" || *traefikTokenFile != "" {
		if *traefikOrigin == "" || *traefikTokenFile == "" {
			log.Fatal("Traefik requires both helper origin and token file")
		}
		token, err := traefikclient.LoadToken(*traefikTokenFile)
		if err != nil {
			log.Fatal("Traefik helper token is unavailable or unsafe")
		}
		client, err := traefikclient.New(*traefikOrigin, token)
		if err != nil {
			log.Fatal("Traefik helper configuration is invalid")
		}
		srv.WithTraefik(client)
	}
	if *traefikDynamicDir != "" {
		abs, err := filepath.Abs(*traefikDynamicDir)
		if err != nil {
			log.Fatal("Traefik dynamic directory is invalid")
		}
		info, err := os.Stat(abs)
		if err != nil || !info.IsDir() {
			log.Fatal("Traefik dynamic directory is missing or not a directory")
		}
		srv.WithTraefikDynamicDir(abs)
	}
	if *composeApplyDir != "" {
		abs, err := filepath.Abs(*composeApplyDir)
		if err != nil {
			log.Fatal("Compose apply directory is invalid")
		}
		info, err := os.Stat(abs)
		if err != nil || !info.IsDir() {
			log.Fatal("Compose apply directory is missing or not a directory")
		}
		srv.WithComposeApplyDir(abs)
	}
	if *traefikSetupDir != "" {
		abs, err := filepath.Abs(*traefikSetupDir)
		if err != nil {
			log.Fatal("Traefik setup directory is invalid")
		}
		info, err := os.Stat(abs)
		if err != nil || !info.IsDir() {
			log.Fatal("Traefik setup directory is missing or not a directory")
		}
		srv.WithTraefikSetupDir(abs)
	}
	// Arcane is enabled by the ARCANE_API_KEY environment (the URL is optional:
	// without -arcane-url it is derived from a detected host-published 3552 port).
	// Detection only pre-fills the URL; it never enables the path.
	if key := os.Getenv("ARCANE_API_KEY"); key != "" {
		srv.WithArcane(key, *arcaneURL, *arcaneEnv)
	}
	// Container platforms are registered only from these startup flags; no API
	// can add a socket, API endpoint or credential.
	var registrations []platform.Registration
	if *metadataSocket != "" || *metadataToken != "" || *metadataRouting != "" {
		if *composeFixture || *metadataSocket == "" || *metadataToken == "" || *metadataUID > 0xffffffff {
			log.Fatal("metadata broker configuration is incomplete or conflicts with fixture mode")
		}
		token, err := traefikclient.LoadToken(*metadataToken)
		if err != nil {
			log.Fatal("private metadata credential unavailable")
		}
		routing := composediscovery.Context{Networks: []string{}, Entrypoints: []string{}, Resolvers: []string{}}
		if *metadataRouting != "" {
			routing, err = dockerbroker.LoadRouting(*metadataRouting)
			if err != nil {
				log.Fatal("metadata preview context invalid")
			}
		}
		client, err := dockerbroker.NewClient(*metadataSocket, token, uint32(*metadataUID), routing)
		if err != nil {
			log.Fatal("private metadata transport unavailable")
		}
		srv.WithComposeDiscovery(client)
		registrations = append(registrations, composePlatform("docker-local", "Docker (rootless)", "docker-metadata-broker:"+*metadataSocket, client,
			composeadapter.Options{Kind: platform.KindDocker, Distribution: platform.DistDockerEngine, Mode: platform.ModeRootless, Auth: platform.AuthBrokerPeerToken, Transport: "unix-metadata-broker", EndpointLabel: "Local rootless Docker metadata broker"}))
	}
	if *composeFixture {
		if !*devHTTP {
			log.Fatal("Compose fixture requires loopback development HTTP mode")
		}
		srv.WithComposeDiscovery(composediscovery.Fixture{})
		registrations = append(registrations, composePlatform("docker-fixture", "Docker (demonstration)", "fixture:docker", composediscovery.Fixture{},
			composeadapter.Options{Kind: platform.KindDocker, Distribution: platform.DistDockerEngine, Mode: platform.ModeRootless, Auth: platform.AuthFixture, Transport: "fixture", EndpointLabel: "Demonstration Docker data"}))
	}
	if *platformFixtures {
		if !*devHTTP {
			log.Fatal("platform fixtures require loopback development HTTP mode")
		}
		registrations = append(registrations, composePlatform("podman-fixture", "Podman (demonstration)", "fixture:podman", podman.Fixture{},
			composeadapter.Options{Kind: platform.KindPodman, Distribution: platform.DistPodman, Mode: platform.ModeRootless, Auth: platform.AuthFixture, Transport: "fixture", EndpointLabel: "Demonstration Podman data", Warnings: podman.Warnings(platform.ModeRootless)}))
		k3s, err := kubernetes.NewFixture()
		if err != nil {
			log.Fatal("K3s fixture invalid")
		}
		registrations = append(registrations, platform.Registration{ID: "k3s-fixture", DisplayName: "K3s (demonstration)", ConnectionRef: "fixture:k3s", Adapter: k3s})
	}
	if len(registrations) > 0 {
		registry, err := platform.NewRegistry(registrations...)
		if err != nil {
			log.Fatal("container platform registry configuration is invalid")
		}
		srv.WithPlatforms(registry)
		if *identityConfig != "" {
			cfg, err := containeridentity.LoadConfig(*identityConfig)
			if err != nil {
				log.Fatal("container identity configuration invalid")
			}
			for id := range cfg.Platforms {
				if !registry.Has(id) {
					log.Fatal("container identity configuration names an unregistered platform")
				}
			}
			srv.WithContainerIdentity(cfg)
		}
	} else if *identityConfig != "" {
		log.Fatal("container identity configuration requires a registered container platform")
	}
	srv.WithBroker(brokerClient)
	// Module registry (M2-3): an invalid setting disables every optional module.
	// Outside development the file must be root-owned (hc-api cannot change it).
	mods := modules.LoadOrFailClosed(*modulesFile, !*devHTTP)
	if mods.Reason != "" {
		log.Print(mods.Reason)
	} else if d := mods.Disabled(); len(d) > 0 {
		log.Printf("modules disabled by %s: %v", *modulesFile, d)
	}
	srv.WithModules(mods)
	files := filesinfo.LoadOrFailClosed(*filesFile, !*devHTTP)
	if files.Reason != "" {
		log.Print(files.Reason)
	} else if files.BrowseAvailable() {
		log.Printf("file-manager roots from %s: %d", *filesFile, len(files.PublicRoots()))
	}
	srv.WithFiles(files)
	srv.WithSnapRAIDConfig(*snapraidConfig)
	if webui.FS() == nil {
		log.Print("warning: UI not embedded; serving API only")
	}

	hs := &http.Server{
		Addr:              *listen,
		Handler:           srv,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		// Long enough for a service start/stop/restart to finish and be
		// verified (broker op timeout 55 s, client 75 s).
		WriteTimeout:   120 * time.Second,
		IdleTimeout:    120 * time.Second,
		MaxHeaderBytes: 32 << 10,
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		sh, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = hs.Shutdown(sh)
	}()
	log.Printf("hc-api %s listening on %s (tls=%v)", api.Version, *listen, useTLS)
	if useTLS {
		err = hs.ListenAndServeTLS(*tlsCert, *tlsKey)
	} else {
		err = hs.ListenAndServe()
	}
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

func isLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func composePlatform(id, name, ref string, p composediscovery.Provider, o composeadapter.Options) platform.Registration {
	a, err := composeadapter.New(p, o)
	if err != nil {
		log.Fatal("container platform adapter configuration is invalid")
	}
	return platform.Registration{ID: id, DisplayName: name, ConnectionRef: ref, Adapter: a}
}
