// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package ops

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"homelab-control/backend/internal/broker/proto"
	"homelab-control/backend/internal/dockerinfo"
	"homelab-control/backend/internal/dockerprobe"
)

func dockerEP(id string) dockerinfo.EndpointStatus {
	return dockerinfo.EndpointStatus{ID: id, Label: "System Docker", Mode: dockerinfo.ModeRootful, Reachable: true}
}

// The broker must outwait the helper, and the client must outwait the broker,
// or a slow but valid answer is cut off (same rule as the storage helpers).
func TestDockerOpTimeoutsOutlastTheHelper(t *testing.T) {
	if dockerProbeTimeout <= dockerprobe.OpTimeout {
		t.Fatalf("broker wait %v must exceed the helper budget %v", dockerProbeTimeout, dockerprobe.OpTimeout)
	}
	reg := Registry()
	for _, name := range []string{"docker.endpoints.list", "docker.inventory", "docker.onboarding.detect"} {
		if op := reg[name]; op.Timeout <= dockerProbeTimeout {
			t.Errorf("%s: op timeout %v does not exceed the helper wait %v", name, op.Timeout, dockerProbeTimeout)
		}
	}
}

func TestDockerOpsAskTheHelper(t *testing.T) {
	var seen []dockerinfo.ProbeRequest
	env := &Env{DockerProbe: func(_ context.Context, req dockerinfo.ProbeRequest) (dockerinfo.ProbeResult, error) {
		seen = append(seen, req)
		res := dockerinfo.ProbeResult{Version: 1}
		switch req.Op {
		case dockerinfo.OpEndpoints:
			res.ConfigSource, res.Endpoints = "default", []dockerinfo.EndpointStatus{dockerEP("system")}
		case dockerinfo.OpInventory:
			res.Inventory = &dockerinfo.Inventory{Endpoint: dockerEP(req.Endpoint)}
		case dockerinfo.OpDetect:
			res.Detect = &dockerinfo.Detect{}
		}
		return res, nil
	}}
	got, err := dockerEndpointsList(context.Background(), env, nil)
	if l := got.(dockerinfo.EndpointList); err != nil || l.Helper != dockerinfo.HelperAvailable || l.ConfigSource != "default" || len(l.Endpoints) != 1 {
		t.Fatalf("%v %+v", err, got)
	}
	got, err = dockerInventory(context.Background(), env, json.RawMessage(`{"endpoint":"system"}`))
	if v := got.(dockerinfo.InventoryView); err != nil || v.Helper != dockerinfo.HelperAvailable || v.Inventory == nil {
		t.Fatalf("%v %+v", err, got)
	}
	got, err = dockerOnboardingDetect(context.Background(), env, nil)
	if v := got.(dockerinfo.DetectView); err != nil || v.Helper != dockerinfo.HelperAvailable || v.Detect == nil {
		t.Fatalf("%v %+v", err, got)
	}
	if len(seen) != 3 || seen[1].Endpoint != "system" || seen[0].Endpoint != "" || seen[2].Op != dockerinfo.OpDetect {
		t.Fatalf("requests: %+v", seen)
	}
}

func TestDockerOpsRejectArgs(t *testing.T) {
	env := &Env{DockerProbe: func(context.Context, dockerinfo.ProbeRequest) (dockerinfo.ProbeResult, error) {
		t.Fatal("helper called with bad args")
		return dockerinfo.ProbeResult{}, nil
	}}
	for _, raw := range []string{`{"endpoint":"/var/run/docker.sock"}`, `{"endpoint":"system","socket":"/x"}`, `{}`, `{"endpoint":"SYSTEM"}`} {
		var pe *proto.Error
		if _, err := dockerInventory(context.Background(), env, json.RawMessage(raw)); !errors.As(err, &pe) || pe.Code != proto.CodeBadRequest {
			t.Fatalf("%s: %v", raw, err)
		}
		if dockerInventoryAuditArgs(json.RawMessage(raw)) != "invalid args" {
			t.Fatalf("audit echoed %s", raw)
		}
	}
	if dockerInventoryAuditArgs(json.RawMessage(`{"endpoint":"alice"}`)) != "endpoint=alice" {
		t.Fatal("audit args")
	}
	for _, h := range []func(context.Context, *Env, json.RawMessage) (any, error){dockerEndpointsList, dockerOnboardingDetect} {
		if _, err := h(context.Background(), env, json.RawMessage(`{"x":1}`)); err == nil {
			t.Fatal("args accepted")
		}
	}
}

func TestDockerOpsHelperStates(t *testing.T) {
	answer := func(res dockerinfo.ProbeResult, err error) *Env {
		return &Env{DockerProbe: func(context.Context, dockerinfo.ProbeRequest) (dockerinfo.ProbeResult, error) { return res, err }}
	}
	// Unavailable passes the helper's operator reason through.
	got, _ := dockerEndpointsList(context.Background(), answer(dockerinfo.ProbeResult{Version: 1, Unavailable: "docker.json must be owned by root"}, nil), nil)
	if l := got.(dockerinfo.EndpointList); l.Helper != dockerinfo.HelperUnavailable || !strings.Contains(l.Reason, "owned by root") || l.Endpoints == nil {
		t.Fatalf("%+v", l)
	}
	// Transport errors never leak.
	got, _ = dockerOnboardingDetect(context.Background(), answer(dockerinfo.ProbeResult{}, errors.New("dial /secret/path: boom")), nil)
	if v := got.(dockerinfo.DetectView); v.Helper != dockerinfo.HelperError || strings.Contains(v.Reason, "secret") {
		t.Fatalf("%+v", v)
	}
	// Unknown endpoint is not_found.
	var pe *proto.Error
	if _, err := dockerInventory(context.Background(), answer(dockerinfo.ProbeResult{Version: 1, Unavailable: "no endpoint", NotFound: true}, nil), json.RawMessage(`{"endpoint":"nope"}`)); !errors.As(err, &pe) || pe.Code != proto.CodeNotFound {
		t.Fatalf("not found: %v", err)
	}
	// An inventory for a different endpoint, or one that fails validation, is an error state.
	for _, inv := range []*dockerinfo.Inventory{
		{Endpoint: dockerEP("other")},
		{Endpoint: dockerEP("system"), Projects: []dockerinfo.Project{{Name: "p", Owner: "portainer"}}},
		nil,
	} {
		got, _ := dockerInventory(context.Background(), answer(dockerinfo.ProbeResult{Version: 1, Inventory: inv}, nil), json.RawMessage(`{"endpoint":"system"}`))
		if v := got.(dockerinfo.InventoryView); v.Helper != dockerinfo.HelperError || v.Inventory != nil {
			t.Fatalf("%+v", v)
		}
	}
}

func TestDockerProbeSocketPath(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "hcdk")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	old := dockerProbeSock
	dockerProbeSock = filepath.Join(dir, "s")
	defer func() { dockerProbeSock = old }()
	env := &Env{}
	// No socket: the helper is reported disabled with operator guidance.
	got, err := dockerEndpointsList(context.Background(), env, nil)
	if l := got.(dockerinfo.EndpointList); err != nil || l.Helper != dockerinfo.HelperDisabled || !strings.Contains(l.Reason, "docker-probe.enabled") {
		t.Fatalf("%v %+v", err, got)
	}
	l, err := net.Listen("unix", dockerProbeSock)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	reqs := make(chan string, 4)
	go func() {
		for i := 0; i < 4; i++ {
			c, err := l.Accept()
			if err != nil {
				return
			}
			if i == 3 {
				// What systemd does when ConditionPathExists fails: close
				// the accepted connection without reading it.
				c.Close()
				continue
			}
			b, _ := io.ReadAll(c)
			reqs <- string(b)
			switch i {
			case 0:
				c.Write([]byte(`{"version":1,"configSource":"file","endpoints":[{"id":"system","label":"S","mode":"rootful","reachable":false,"reason":"the Docker socket does not exist (is the daemon running?)"}]}` + "\n"))
			case 1:
				c.Write([]byte(`{"version":2}`))
			}
			// i == 2: accepted and closed without an answer (marker removed).
			c.Close()
		}
	}()
	got, err = dockerEndpointsList(context.Background(), env, nil)
	if l := got.(dockerinfo.EndpointList); err != nil || l.Helper != dockerinfo.HelperAvailable || l.ConfigSource != "file" || l.Endpoints[0].Reachable {
		t.Fatalf("%v %+v", err, got)
	}
	if r := <-reqs; strings.TrimSpace(r) != `{"version":1,"op":"endpoints"}` {
		t.Fatalf("request: %q", r)
	}
	got, _ = dockerEndpointsList(context.Background(), env, nil)
	if l := got.(dockerinfo.EndpointList); l.Helper != dockerinfo.HelperError {
		t.Fatalf("protocol mismatch accepted: %+v", l)
	}
	for _, what := range []string{"closed after reading", "closed unread"} {
		got, _ = dockerEndpointsList(context.Background(), env, nil)
		if l := got.(dockerinfo.EndpointList); l.Helper != dockerinfo.HelperDisabled || !strings.Contains(l.Reason, "did not start") {
			t.Fatalf("%s (marker removed) must read as disabled with guidance: %+v", what, l)
		}
	}
}
