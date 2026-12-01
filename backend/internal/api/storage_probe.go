// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"homelab-control/backend/internal/auth"
	"homelab-control/backend/internal/broker/proto"
	"homelab-control/backend/internal/storageinfo"
	"homelab-control/backend/internal/storagetools"
)

// storageProbeResult is the broker op's closed helper Result.
type storageProbeResult = storagetools.Result

// handleStorageProbe triggers the on-demand native probe (O-1). It is an
// explicit CSRF-protected POST under the non-default storage.probe scope; it
// is never attached to a polling GET. The body must be empty: devices are
// enumerated by the helper. The result is the same snake_case storageResponse
// as GET /storage, with the probe's partial/refusal state folded into
// graph.status and graph.notes, lsblk signatures merged onto nodes, SMART
// readings on disks, and the pvs/lvs inventory.
func (s *Server) handleStorageProbe(w http.ResponseWriter, r *http.Request, sess *auth.Session, _ string) {
	if !auth.CheckCSRF(sess, r.Header.Get("X-CSRF-Token")) {
		writeError(w, http.StatusForbidden, "csrf_rejected", "missing or invalid CSRF token")
		return
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1))
	if len(body) > 0 {
		writeError(w, http.StatusBadRequest, "bad_request", "this endpoint takes no request body")
		return
	}
	if s.audit == nil {
		writeError(w, http.StatusServiceUnavailable, "audit_unavailable", "The probe cannot run because its access could not be audited.")
		return
	}
	if s.storageCollect == nil || s.storageSem == nil {
		writeError(w, http.StatusServiceUnavailable, "storage_unavailable", "Storage collection is unavailable.")
		return
	}

	// Count-only audit (never identifiers); the probe wakes disks.
	if err := s.auditLog("storage.probe", sess.Username, r, "requested", ""); err != nil {
		writeError(w, http.StatusServiceUnavailable, "audit_unavailable", "The probe cannot run because its access could not be audited.")
		return
	}

	// Single-flight: one probe at a time. A busy refusal does not wake disks,
	// but the request was already counted, so close that row. Leaving it as
	// "requested" would look like a probe that never finished.
	select {
	case s.storageSem <- struct{}{}:
		defer func() { <-s.storageSem }()
	default:
		if err := s.auditLog("storage.probe", sess.Username, r, "conflict", ""); err != nil {
			writeError(w, http.StatusServiceUnavailable, "audit_unavailable", "The probe refusal could not be audited.")
			return
		}
		writeError(w, http.StatusConflict, "conflict", "A storage probe is already in progress.")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()

	var probe storageProbeResult
	if err := s.broker.Call(ctx, "storage.probe", actorFor(sess), &probe); err != nil {
		_ = s.auditLog("storage.probe", sess.Username, r, "unavailable", "")
		brokerError(w, err)
		return
	}
	if probe.Code == "" {
		s.lastProbe.put(probe)
	}
	// A typed helper refusal is an HTTP 503, not a 200 with graph.status.
	if probe.Code == "device_policy_unresolved" {
		_ = s.auditLog("storage.probe", sess.Username, r, "unavailable", "device_policy_unresolved")
		writeError(w, http.StatusServiceUnavailable, "storage_probe_unavailable", "The storage probe helper refused: required block-device classes are not available.")
		return
	}

	// Collect the unprivileged base graph, then fold in the probe outcome.
	collectedAt := time.Now().UTC()
	g, err := s.storageCollect(ctx)
	if err != nil || ctx.Err() != nil {
		_ = s.auditLog("storage.probe", sess.Username, r, "unavailable", "")
		writeError(w, http.StatusServiceUnavailable, "storage_unavailable", "Storage metadata could not be collected safely.")
		return
	}
	mergeProbe(&g, probe)
	storageinfo.AttachSMART(&g, probe.SMART)
	addProbeLVM(&g, probe)
	applyProbeOutcome(&g, probe)

	if err = s.auditLog("storage.probe", sess.Username, r, "collected", "nodes="+strconv.Itoa(len(g.Nodes))); err != nil {
		writeError(w, http.StatusServiceUnavailable, "audit_unavailable", "The probe result cannot be returned because its access could not be audited.")
		return
	}
	writeJSON(w, http.StatusOK, storageResponse{CollectedAt: collectedAt, ReadOnly: true, Graph: g})
}

// mergeProbe is storageinfo.MergeProbedSignatures for a probe result.
func mergeProbe(g *storageinfo.Graph, probe storageProbeResult) {
	storageinfo.MergeProbedSignatures(g, probe.Blocks, probe.ByID)
}

// addProbeLVM decodes the helper's pvs/lvs --readonly reports. They are
// metadata-only: --readonly does not query device-mapper, so live RAID sync,
// cache and health state are not shown. PV-to-disk links are decided by
// storageinfo from device numbers.
func addProbeLVM(g *storageinfo.Graph, probe storageProbeResult) {
	if len(probe.LVS) == 0 || len(probe.PVS) == 0 {
		return
	}
	inv, err := storageinfo.ParseLVM(bytes.NewReader(probe.LVS), storageinfo.ModeMetadataOnly)
	if err == nil {
		inv.PhysicalVolumes, err = storageinfo.ParsePVS(bytes.NewReader(probe.PVS), storageinfo.ModeMetadataOnly)
	}
	if err != nil {
		g.Notes = append(g.Notes, "LVM report could not be read: "+err.Error())
		if statusRank("partial") > statusRank(g.Status) {
			g.Status = "partial"
		}
		return
	}
	storageinfo.AddLVM(g, inv)
}

// applyProbeOutcome sets graph.status/notes from the typed helper result
// without erasing a worse base status. device_policy_unresolved is
// "unavailable", Partial is "partial", otherwise "ok"; the worse of the base
// and probe status wins, and helper errors are appended as notes.
func applyProbeOutcome(g *storageinfo.Graph, probe storageProbeResult) {
	probeStatus := "ok"
	switch probe.Code {
	case storagetools.CodeDevicePolicyUnresolved:
		probeStatus = "unavailable"
	default:
		if probe.Partial {
			probeStatus = "partial"
		}
	}
	if statusRank(probeStatus) > statusRank(g.Status) {
		g.Status = probeStatus
	}
	g.Notes = append(g.Notes, probe.Errors...)
}

func statusRank(s string) int {
	switch s {
	case "partial":
		return 1
	case "unavailable":
		return 2
	default:
		return 0 // "ok" and empty
	}
}

// probeCache holds the last successful full probe. The broker allows one full
// probe per 30 s (it wakes disks for SMART), so a replacement plan made right
// after another plan or the Probe button would otherwise lose the by-id names
// and signatures.
type probeCache struct {
	mu  sync.Mutex
	at  time.Time
	res storageProbeResult
}

// probeReuseWindow bounds how old a reused probe may be. The plan is advisory:
// hc-storage-replace probes and reads the new disk itself before anything runs.
const probeReuseWindow = 2 * time.Minute

// probeRetryEvery and probeRetryFor bound the wait for a fresh probe when
// the reused one is stale (test seams).
var (
	probeRetryEvery = 3 * time.Second
	probeRetryFor   = 35 * time.Second
)

func (c *probeCache) put(res storageProbeResult) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at, c.res = time.Now(), res
}

func (c *probeCache) recent() (storageProbeResult, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.res, !c.at.IsZero() && time.Since(c.at) < probeReuseWindow
}

// probeForPlan runs the full probe for a replacement plan. When the broker
// rate-limits it, the last successful probe is reused if it is recent and
// lists every whole disk in g. A drive inserted since that probe has no by-id
// name in it, so the call then waits (up to probeRetryFor) for a fresh probe.
func (s *Server) probeForPlan(ctx context.Context, sess *auth.Session, g storageinfo.Graph) (storageProbeResult, bool) {
	deadline := time.Now().Add(probeRetryFor)
	for {
		var probe storageProbeResult
		err := s.broker.Call(ctx, "storage.probe", actorFor(sess), &probe)
		if err == nil && probe.Code == "" {
			s.lastProbe.put(probe)
			return probe, true
		}
		var pe *proto.Error
		if !errors.As(err, &pe) || pe.Code != proto.CodeRateLimited {
			return storageProbeResult{}, false
		}
		if cached, ok := s.lastProbe.recent(); ok && coversDisks(cached, g) {
			return cached, true
		}
		if time.Now().After(deadline) {
			return storageProbeResult{}, false
		}
		select {
		case <-ctx.Done():
			return storageProbeResult{}, false
		case <-time.After(probeRetryEvery):
		}
	}
}

// coversDisks reports whether a probe describes every whole disk of g as it
// is now. Kernel names are reused: a disk inserted after another was pulled
// can get the old one's name, so the probe's row must also be the same disk
// (same serial when the inventory knows one, else the same size). A probe of
// the pulled disk would otherwise lend its by-id name and signatures to the
// new one.
func coversDisks(p storageProbeResult, g storageinfo.Graph) bool {
	rows := make(map[string]storagetools.BlockDevice, len(p.Blocks))
	for _, b := range p.Blocks {
		rows[b.KName] = b
	}
	for _, n := range g.Nodes {
		if n.Kind != storageinfo.KindBlock {
			continue
		}
		b, ok := rows[n.Name]
		if !ok {
			return false
		}
		serial := ""
		for _, id := range n.Identifiers {
			if id.Kind == storageinfo.KindSerial {
				serial = id.Value
			}
		}
		switch {
		case serial != "":
			if strings.TrimSpace(b.Serial) != serial {
				return false
			}
		case b.Size == nil || n.SizeBytes != *b.Size:
			return false
		}
	}
	return true
}
