// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

// Package brokerclient is hc-api's client for the privileged broker. It only
// speaks the wire protocol; it contains no privileged code (guard-tested).
package brokerclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"homelab-control/backend/internal/storagetools"
	"net"
	"time"

	"homelab-control/backend/internal/broker/proto"
)

// ErrUnavailable means no broker response was available.
var ErrUnavailable = errors.New("broker unavailable")

// ErrNotSent indicates that the broker connection was never established.
// Once a write is attempted, a lost reply cannot rule out execution.
var ErrNotSent = fmt.Errorf("%w: request not sent", ErrUnavailable)

// Client calls the broker over a Unix socket.
type Client struct {
	Socket  string
	Timeout time.Duration
}

// opTimeouts are longer client deadlines for ops that wait on systemd jobs.
// They exceed the broker's own op timeout so the broker's answer (including
// an "uncertain" outcome) is received rather than cut off.
var opTimeouts = map[string]time.Duration{
	// M9-2: the replacement helper probes afresh on both calls (broker 2 min and 8 min).
	"storage.replace.plan":  150 * time.Second,
	"storage.replace.apply": 9 * time.Minute,
	"services.unit.apply":   75 * time.Second,
	// M2-3: plan 15 s and apply 55 s in the broker (revalidation including the
	// boot-pull walk, the root template, read-back).
	"services.enablement.plan":  20 * time.Second,
	"services.enablement.apply": 75 * time.Second,
	// M2-6: apply 55 s in the broker (revalidation, sequential hostnamectl/
	// timedatectl templates, read-back).
	"host.settings.apply": 75 * time.Second,
	// Read-only ops with a 15 s broker timeout (equal deadlines could cut off
	// the broker's own timeout answer).
	"services.timers.list":  20 * time.Second,
	"services.sockets.list": 20 * time.Second,
	"services.unit.logs":    20 * time.Second,
	// SnapRAID status loads the content file in the helper (broker budget 60s).
	"mergerfs.snapraid.status": 75 * time.Second,
	// M11: two nft runs in hc-net-probe (broker budget 30 s).
	"network.firewall.config": 40 * time.Second,
	// M12-1: hc-docker-probe answers within 30 s (broker budget 40 s).
	"docker.endpoints.list":    50 * time.Second,
	"docker.inventory":         50 * time.Second,
	"docker.onboarding.detect": 50 * time.Second,
	// M12-2: hc-docker-compose (broker budgets: reads 40 s, plans 2 min and
	// 90 s, applies 12 min, 5 min, 90 s and 2 min).
	"docker.project.source":          50 * time.Second,
	"docker.project.reveal":          50 * time.Second,
	"docker.project.lifecycle.plan":  130 * time.Second,
	"docker.project.lifecycle.apply": 13 * time.Minute,
	"docker.project.destroy.plan":    130 * time.Second,
	"docker.project.destroy.apply":   6 * time.Minute,
	"docker.project.adopt.plan":      100 * time.Second,
	"docker.project.adopt.apply":     100 * time.Second,
	"docker.project.edit.plan":       130 * time.Second,
	"docker.project.edit.apply":      130 * time.Second,
	// M12-2: hc-files-perms walks are bounded by MaxEntries (broker budget
	// 4 min 20 s; onboarding apply rescans before it creates, 8 min 20 s).
	"files.permissions.check": 5 * time.Minute,
	"files.permissions.plan":  5 * time.Minute,
	"files.permissions.apply": 5 * time.Minute,
	"docker.onboarding.plan":  5 * time.Minute,
	"docker.onboarding.apply": 9 * time.Minute,
	// Pool and maintain applies wait on the helper (broker budget 90s).
	"mergerfs.pool.apply":     110 * time.Second,
	"mergerfs.maintain.apply": 110 * time.Second,
	// M4-1b: package queries have a 30 s broker timeout (cache-only reads can
	// scan a large local package DB), so clients wait longer than that.
	"packages.installed":  40 * time.Second,
	"packages.updates":    40 * time.Second,
	"packages.sources":    40 * time.Second,
	"packages.search":     40 * time.Second,
	"packages.simulation": 40 * time.Second,
	// Owner 2026-11-24: APT settings and mirror ops; apply waits for the
	// helper (20 s) and an apt-config read-back.
	"packages.aptconfig.read":    25 * time.Second,
	"packages.aptconfig.plan":    20 * time.Second,
	"packages.aptconfig.apply":   50 * time.Second,
	"packages.mirrors.inventory": 20 * time.Second,
	"packages.mirror.plan":       20 * time.Second,
	"packages.mirror.apply":      50 * time.Second,
	// Storage helper ops: the broker allows the helper's budget plus a relay
	// margin; the client waits longer so the broker's answer (a Partial
	// report or a deadline) is received rather than cut off.
	"storage.probe": storagetools.HelperBudget("") + helperClientMargin,
	"zfs.status":    storagetools.HelperBudget(storagetools.ScopeZFS) + helperClientMargin,
	"btrfs.status":  storagetools.HelperBudget(storagetools.ScopeBtrfs) + helperClientMargin,
	"mdadm.status":  storagetools.HelperBudget(storagetools.ScopeMd) + helperClientMargin,
	"lvm.status":    storagetools.HelperBudget(storagetools.ScopeLVM) + helperClientMargin,
	"ext4.status":   storagetools.HelperBudget(storagetools.ScopeExt4) + helperClientMargin,
	"xfs.status":    storagetools.HelperBudget(storagetools.ScopeXFS) + helperClientMargin,
	// services.systemctl.apply uses the same 55s broker budget as the other
	// disruptive applies. The client must outlive it.
	"services.systemctl.plan":  20 * time.Second,
	"services.systemctl.apply": 70 * time.Second,
	// ext4 format: plan is a 15s root read; apply's broker budget is 9 minutes
	// so a large disk can finish. The client must outlive both.
	"ext4.format.plan":  40 * time.Second,
	"ext4.format.apply": 11 * time.Minute,
	// GPT partition: plan is a short root read; apply's broker budget is 3 minutes.
	"storage.partition.plan":  40 * time.Second,
	"storage.partition.apply": 6 * time.Minute,
	// Mounts: apply budgets of 4 and 3 minutes (systemctl calls of 30s each).
	"storage.mount.plan":    40 * time.Second,
	"storage.mount.apply":   5 * time.Minute,
	"storage.unmount.plan":  40 * time.Second,
	"storage.unmount.apply": 4 * time.Minute,
	// LVM create: apply's broker budget is about 26.5 minutes (commands and
	// the open-file check of up to 18 disks).
	"storage.lvm.create.plan":  50 * time.Second,
	"storage.lvm.create.apply": 28 * time.Minute,
}

// helperClientMargin covers the broker's relay margin and the socket round
// trip on top of the storage helper's budget.
const helperClientMargin = 15 * time.Second

// deadline is the client deadline for op.
func (c *Client) deadline(op string) time.Duration {
	timeout := c.Timeout
	if t, ok := opTimeouts[op]; ok && t > timeout {
		timeout = t
	}
	return timeout
}

// DefaultDeadline is the deadline a client made by New uses for op (tests).
func DefaultDeadline(op string) time.Duration { return New("").deadline(op) }

// New returns a client for the given socket path.
func New(socket string) *Client { return &Client{Socket: socket, Timeout: 15 * time.Second} }

// Call performs one argument-free operation and decodes the result into out
// (may be nil). Broker-side failures are returned as *proto.Error.
func (c *Client) Call(ctx context.Context, op string, actor proto.Actor, out any) error {
	return c.CallWithArgs(ctx, op, nil, actor, out)
}

// CallWithArgs performs one operation with typed arguments (encoded as JSON).
func (c *Client) CallWithArgs(ctx context.Context, op string, args any, actor proto.Actor, out any) error {
	if c == nil || c.Socket == "" {
		return ErrNotSent
	}
	var raw json.RawMessage
	if args != nil {
		b, err := json.Marshal(args)
		if err != nil {
			return err
		}
		raw = b
	}
	timeout := c.deadline(op)
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", c.Socket)
	if err != nil {
		return ErrNotSent
	}
	defer conn.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	// The broker may answer (e.g. reject the peer) and close before reading
	// the request, so a failed write is not final: read the reply regardless.
	_ = proto.WriteFrame(conn, proto.Request{V: proto.Version, Op: op, Args: raw, Actor: actor}, proto.MaxRequest)
	var resp proto.Response
	if err := proto.ReadFrame(conn, &resp, proto.MaxResponse); err != nil {
		return ErrUnavailable
	}
	if !resp.OK {
		if resp.Error == nil {
			return &proto.Error{Code: proto.CodeInternal, Message: "broker returned no result"}
		}
		return resp.Error
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(resp.Result, out)
}
