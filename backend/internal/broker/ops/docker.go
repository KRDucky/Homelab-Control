// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package ops

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"syscall"
	"time"

	"homelab-control/backend/internal/broker/proto"
	"homelab-control/backend/internal/dockerinfo"
)

// M12-1 (ADR 0008 Amendment 22, Proposed): read-only Docker views. The broker
// holds no Docker access: it is not in the docker group and its sandbox
// allows only AF_UNIX to its own helpers. Each op dials the opt-in,
// socket-activated hc-docker-probe helper, which alone opens Docker sockets,
// and re-validates the helper's answer before returning it.

// dockerProbeSock is the hc-docker-probe helper socket; tests point it elsewhere.
var dockerProbeSock = "/run/homelab-control/docker-probe.sock"

// dockerProbeTimeout is the broker's wait on the helper (its own budget is
// dockerprobe.OpTimeout = 30 s).
const dockerProbeTimeout = 33 * time.Second

// dockerProbeMaxAnswer keeps the helper's answer under the broker's frame cap.
const dockerProbeMaxAnswer = proto.MaxResponse - 64<<10

var (
	errDockerProbeDisabled = errors.New("docker probe disabled")
	// errDockerProbeNoAnswer: the socket accepted the connection but the
	// helper closed it without an answer. With Accept=yes this is what an
	// enabled socket does when the service's ConditionPathExists fails (the
	// opt-in marker was removed); a helper that died early looks the same.
	errDockerProbeNoAnswer = errors.New("docker probe closed without an answer")
)

func closedEarly(err error) bool {
	return errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE)
}

func (env *Env) callDockerProbe(ctx context.Context, req dockerinfo.ProbeRequest) (dockerinfo.ProbeResult, error) {
	if env.DockerProbe != nil {
		return env.DockerProbe(ctx, req)
	}
	var zero dockerinfo.ProbeResult
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", dockerProbeSock)
	if err != nil {
		if errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED) {
			return zero, errDockerProbeDisabled
		}
		return zero, err
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	body, _ := json.Marshal(req)
	if _, err := conn.Write(append(body, '\n')); err != nil {
		if closedEarly(err) {
			return zero, errDockerProbeNoAnswer
		}
		return zero, err
	}
	if uc, ok := conn.(*net.UnixConn); ok {
		_ = uc.CloseWrite()
	}
	b, err := io.ReadAll(io.LimitReader(conn, dockerProbeMaxAnswer+1))
	if err != nil {
		if closedEarly(err) && len(bytes.TrimSpace(b)) == 0 {
			return zero, errDockerProbeNoAnswer
		}
		return zero, err
	}
	if len(b) > dockerProbeMaxAnswer {
		return zero, errors.New("docker probe answer too large")
	}
	if len(bytes.TrimSpace(b)) == 0 {
		return zero, errDockerProbeNoAnswer
	}
	var res dockerinfo.ProbeResult
	if err := json.Unmarshal(b, &res); err != nil {
		return zero, err
	}
	if res.Version != dockerinfo.ProbeVersion {
		return zero, errors.New("docker probe protocol mismatch")
	}
	return res, nil
}

// Operator wording for helper failures. Helper and Docker internals (paths,
// daemon messages) never reach the answer.
const (
	dockerDisabledReason = "The Docker helper (hc-docker-probe) is not enabled on this host. An administrator enables it with /etc/homelab-control/docker-probe.enabled; see the Docker module documentation."
	dockerErrorReason    = "The Docker helper's answer could not be read."
	dockerNoAnswerReason = "The Docker helper socket is enabled, but the helper did not start or did not answer. Check that /etc/homelab-control/docker-probe.enabled exists, and see journalctl -u 'homelab-control-docker-probe@*'."
)

// askDockerProbe runs one helper call and sorts failures into helper states.
// ok is false when the caller should return the state as it is.
func (env *Env) askDockerProbe(ctx context.Context, req dockerinfo.ProbeRequest) (res dockerinfo.ProbeResult, helper, reason string, ok bool) {
	pctx, cancel := context.WithTimeout(ctx, dockerProbeTimeout)
	defer cancel()
	res, err := env.callDockerProbe(pctx, req)
	switch {
	case errors.Is(err, errDockerProbeDisabled):
		return res, dockerinfo.HelperDisabled, dockerDisabledReason, false
	case errors.Is(err, errDockerProbeNoAnswer):
		return res, dockerinfo.HelperDisabled, dockerNoAnswerReason, false
	case err != nil:
		return res, dockerinfo.HelperError, dockerErrorReason, false
	case res.Unavailable != "":
		return res, dockerinfo.HelperUnavailable, clipReason(res.Unavailable), false
	}
	return res, dockerinfo.HelperAvailable, "", true
}

func clipReason(s string) string {
	if len(s) > 300 {
		return s[:300]
	}
	return s
}

func dockerEndpointsList(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
	if err := requireNoArgs(raw); err != nil {
		return nil, err
	}
	res, helper, reason, ok := env.askDockerProbe(ctx, dockerinfo.ProbeRequest{Version: dockerinfo.ProbeVersion, Op: dockerinfo.OpEndpoints})
	out := dockerinfo.EndpointList{Helper: helper, Reason: reason, Endpoints: []dockerinfo.EndpointStatus{}}
	if !ok {
		return out, nil
	}
	out.ConfigSource, out.Endpoints = res.ConfigSource, res.Endpoints
	if dockerinfo.ValidateEndpoints(out) != nil {
		return dockerinfo.EndpointList{Helper: dockerinfo.HelperError, Reason: dockerErrorReason, Endpoints: []dockerinfo.EndpointStatus{}}, nil
	}
	return out, nil
}

type dockerInventoryArgs struct {
	Endpoint string `json:"endpoint"`
}

func decodeDockerInventoryArgs(raw json.RawMessage) (dockerInventoryArgs, error) {
	var a dockerInventoryArgs
	if err := proto.DecodeArgs(raw, &a); err != nil {
		return a, &proto.Error{Code: proto.CodeBadRequest, Message: "arguments must be {\"endpoint\": string}"}
	}
	if !dockerinfo.ValidID(a.Endpoint) {
		return a, &proto.Error{Code: proto.CodeBadRequest, Message: "endpoint must be a configured endpoint id (lower-case letters, digits, - and _)"}
	}
	return a, nil
}

// dockerInventoryAuditArgs records the endpoint id once it validates.
func dockerInventoryAuditArgs(raw json.RawMessage) string {
	a, err := decodeDockerInventoryArgs(raw)
	if err != nil {
		return "invalid args"
	}
	return "endpoint=" + a.Endpoint
}

func dockerInventory(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
	a, err := decodeDockerInventoryArgs(raw)
	if err != nil {
		return nil, err
	}
	res, helper, reason, ok := env.askDockerProbe(ctx, dockerinfo.ProbeRequest{Version: dockerinfo.ProbeVersion, Op: dockerinfo.OpInventory, Endpoint: a.Endpoint})
	if res.NotFound {
		return nil, &proto.Error{Code: proto.CodeNotFound, Message: "no Docker endpoint with this id is configured"}
	}
	out := dockerinfo.InventoryView{Helper: helper, Reason: reason}
	if !ok {
		return out, nil
	}
	if res.Inventory == nil || res.Inventory.Endpoint.ID != a.Endpoint || dockerinfo.ValidateInventory(*res.Inventory) != nil {
		return dockerinfo.InventoryView{Helper: dockerinfo.HelperError, Reason: dockerErrorReason}, nil
	}
	out.Inventory = res.Inventory
	return out, nil
}

func dockerOnboardingDetect(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
	if err := requireNoArgs(raw); err != nil {
		return nil, err
	}
	res, helper, reason, ok := env.askDockerProbe(ctx, dockerinfo.ProbeRequest{Version: dockerinfo.ProbeVersion, Op: dockerinfo.OpDetect})
	out := dockerinfo.DetectView{Helper: helper, Reason: reason}
	if !ok {
		return out, nil
	}
	if res.Detect == nil || dockerinfo.ValidateDetect(*res.Detect) != nil {
		return dockerinfo.DetectView{Helper: dockerinfo.HelperError, Reason: dockerErrorReason}, nil
	}
	out.Detect = res.Detect
	return out, nil
}
