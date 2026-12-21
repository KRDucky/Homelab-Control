// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

// Command hc-storage-replace is the M9-2 guided drive replacement helper. It
// reads one replaceexec.Request from stdin and writes one Result to stdout.
//
// Every call re-plans from fresh evidence: the storage tools' own reports
// (zpool status, mdadm --detail or the Btrfs reports, and lsblk for on-disk
// signatures, all through storageprobe) and the storage graph, and the new
// disk is read directly (inspect.go: exclusive open, wipefs --no-act, sysfs,
// its first and last MiB), so lsblk alone never certifies it blank. A review
// returns the plan and the digest of its commands. An apply re-plans, and runs
// the commands only when the plan is still accepted, its digest equals the
// reviewed one and the typed serial is the new disk's label serial. Each
// command must match replaceexec's closed grammar; the first failure stops
// the run. It is socket-activated for the broker's storage.replace ops.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"homelab-control/backend/internal/replaceexec"
	"homelab-control/backend/internal/replaceplan"
	"homelab-control/backend/internal/storageinfo"
	"homelab-control/backend/internal/storageprobe"
	"homelab-control/backend/internal/storagetools"
)

const (
	maxRequestBytes = 16 << 10
	maxOutputBytes  = 4 << 10
	commandTimeout  = 2 * time.Minute
)

// toolCandidates are where the distributions install the three tools.
var toolCandidates = map[string][]string{
	"zpool": {"/usr/sbin/zpool", "/sbin/zpool"},
	"mdadm": {"/usr/sbin/mdadm", "/sbin/mdadm"},
	"btrfs": {"/usr/bin/btrfs", "/bin/btrfs", "/usr/sbin/btrfs", "/sbin/btrfs"},
	// wipefs runs only as "wipefs --no-act --json /dev/<new disk>" (inspect.go);
	// it is not in replaceexec's grammar, so no reviewed command can call it.
	"wipefs": {"/usr/sbin/wipefs", "/sbin/wipefs"},
}

// deps is the helper's I/O, replaced in tests.
type deps struct {
	probe func(ctx context.Context, scope string) storagetools.Result
	graph func(ctx context.Context) (storageinfo.Graph, error)
	run   func(ctx context.Context, argv []string) (int, string, error)
	// inspect reads the new disk itself (exclusive open, wipefs, sysfs, data).
	inspect func(ctx context.Context, kname string) replaceplan.DeviceEvidence
}

func main() {
	d := deps{probe: probe, graph: func(ctx context.Context) (storageinfo.Graph, error) { return storageinfo.Collect(ctx, "/") }, run: run}
	d.inspect = func(ctx context.Context, kname string) replaceplan.DeviceEvidence {
		return inspectDisk(ctx, kname, run)
	}
	if err := serve(os.Stdin, os.Stdout, d); err != nil {
		fmt.Fprintln(os.Stderr, "hc-storage-replace:", err)
		os.Exit(1)
	}
}

func serve(in io.Reader, out io.Writer, d deps) error {
	b, err := io.ReadAll(io.LimitReader(in, maxRequestBytes+1))
	if err != nil {
		return err
	}
	if len(b) > maxRequestBytes {
		return errors.New("request too large")
	}
	var req replaceexec.Request
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return fmt.Errorf("request: %w", err)
	}
	body, err := json.Marshal(handle(context.Background(), req, d))
	if err != nil {
		return err
	}
	_, err = out.Write(append(body, '\n'))
	return err
}

var scopes = map[string]string{
	replaceplan.TechZFS:   storagetools.ScopeZFS,
	replaceplan.TechMD:    storagetools.ScopeMd,
	replaceplan.TechBtrfs: storagetools.ScopeBtrfs,
}

func handle(ctx context.Context, req replaceexec.Request, d deps) replaceexec.Result {
	res := replaceexec.Result{Version: replaceexec.ProtocolVersion, Commands: [][]string{}}
	refuse := func(why string) replaceexec.Result { res.Refused = why; return res }
	if req.Version != replaceexec.ProtocolVersion || (req.Mode != replaceexec.ModeReview && req.Mode != replaceexec.ModeApply) {
		return refuse("unsupported request")
	}
	scope, ok := scopes[req.Plan.Technology]
	if !ok {
		return refuse("technology must be zfs, md or btrfs")
	}
	// Fresh evidence every time: signatures, the technology's report, the graph.
	full := d.probe(ctx, "")
	tech := d.probe(ctx, scope)
	g, err := d.graph(ctx)
	if err != nil {
		return refuse("the storage graph could not be read")
	}
	if len(full.Blocks) > 0 {
		storageinfo.MergeProbedSignatures(&g, full.Blocks, full.ByID)
	}
	facts := replaceplan.Facts{Graph: g, ZFS: tech.ZFS, MD: tech.Md, Btrfs: tech.Btrfs}
	res.Report = replaceplan.Plan(req.Plan, facts)
	// Say why a report or signatures are missing instead of only failing.
	for _, e := range append(append([]string{}, full.Errors...), tech.Errors...) {
		res.Report.Notes = append(res.Report.Notes, "Storage tools: "+e)
	}
	// lsblk alone never certifies the new disk blank: read the disk itself.
	if res.Report.New != nil && res.Report.New.Node != "" {
		replaceplan.ApplyDeviceEvidence(&res.Report, d.inspect(ctx, res.Report.New.Node))
	}
	cmds, err := replaceexec.Commands(res.Report)
	switch {
	case !res.Report.OK:
		return refuse("the plan's checks do not pass")
	case err != nil:
		return refuse("this plan has a step the helper does not run (copying a partition table); do that step by hand first")
	}
	// The apply needs the new disk's label serial typed in: its own, or an
	// NVMe controller serial no other disk shares (replaceplan ConfirmWith).
	// A disk without one can never be confirmed, so it is refused at review,
	// before a token is issued, instead of at apply with a misleading message.
	if res.Report.New == nil || res.Report.New.ConfirmWith == "" {
		return refuse("the new disk has no label serial that tells it apart (an NVMe controller serial shared by several namespaces, or none), so the typed label-serial confirmation cannot be done here; nothing was run")
	}
	res.Commands = cmds
	res.Digest = replaceexec.Digest(req.Plan, res.Report, cmds)
	if req.Mode == replaceexec.ModeReview {
		return res
	}
	if req.Digest == "" || req.Digest != res.Digest {
		return refuse("the disks or the pool changed since the plan was reviewed; nothing was run")
	}
	if res.Report.New == nil || res.Report.New.ConfirmWith == "" || req.ConfirmSerial != res.Report.New.ConfirmWith {
		return refuse("the typed serial is not the new disk's label serial; nothing was run")
	}
	for _, argv := range cmds {
		if !replaceexec.ValidArgv(argv) {
			return refuse("a command is outside the reviewed grammar; nothing further was run")
		}
		code, output, err := d.run(ctx, argv)
		step := replaceexec.StepResult{Argv: argv, ExitCode: code, Output: output}
		if err != nil {
			step.ExitCode = -1
			step.Output = strings.TrimSpace(output + " " + err.Error())
		}
		res.Steps = append(res.Steps, step)
		if step.ExitCode != 0 {
			break
		}
	}
	return res
}

func probe(ctx context.Context, scope string) storagetools.Result {
	if err := storageprobe.ResolveToolPaths(); err != nil {
		return storagetools.Result{Version: storagetools.ProtocolVersion, Errors: []string{err.Error()}}
	}
	return probeWith(ctx, scope, storageprobe.Run, storageprobe.MinRunInterval())
}

// probeWith runs one scoped probe. storageprobe admits one Run per interval
// in a process and the helper probes twice per request, so a refusal for
// that reason is retried once after the interval.
func probeWith(ctx context.Context, scope string, runProbe func(context.Context, storagetools.Request) storagetools.Result, interval time.Duration) storagetools.Result {
	req := storagetools.Request{Version: storagetools.ProtocolVersion, Scope: scope}
	res := runProbe(ctx, req)
	if !slices.Contains(res.Errors, storageprobe.RateLimited) {
		return res
	}
	t := time.NewTimer(interval + interval/10)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return res
	case <-t.C:
	}
	return runProbe(ctx, req)
}

// run executes one grammar-checked argv with a trusted binary, a fixed
// environment and a timeout, and returns its exit status and capped output.
func run(ctx context.Context, argv []string) (int, string, error) {
	bin, err := storageprobe.SecureToolPath(toolCandidates[argv[0]])
	if err != nil {
		return -1, "", fmt.Errorf("%s is not installed in a trusted location", argv[0])
	}
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, argv[1:]...)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	var outBuf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &outBuf, &outBuf
	err = cmd.Run()
	text := outBuf.String()
	if len(text) > maxOutputBytes {
		text = text[:maxOutputBytes]
	}
	var ee *exec.ExitError
	switch {
	case errors.As(err, &ee):
		return ee.ExitCode(), text, nil
	case ctx.Err() != nil:
		return -1, text, errors.New("timed out")
	case err != nil:
		return -1, text, err
	}
	return 0, text, nil
}
