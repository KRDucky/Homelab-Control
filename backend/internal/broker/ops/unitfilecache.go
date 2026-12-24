// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package ops

import (
	"context"
	"strings"
	"sync"
	"time"

	"homelab-control/backend/internal/broker/runner"
)

// unitFilesMaxAge bounds how long the inventory may show a boot state that was
// changed without a systemd reload by something other than this broker (a unit
// file copied into place, `systemctl disable --no-reload`).
const unitFilesMaxAge = time.Minute

// UnitFileCache keeps the installed unit-file list between inventory reads.
// `systemctl list-unit-files` makes PID 1 rescan every unit directory (150-270
// ms of its CPU, HC-040), while list-units answers from memory in under 1 ms.
//
// The kept list is used only while systemd's own load timestamps are
// unchanged, no operation of this broker has run since, and it is younger than
// unitFilesMaxAge. It serves the Services inventory only: plans, applies,
// verification and unit details always read their unit afresh.
//
// Re-reading unit files only after a systemd reload follows Cockpit's services
// page (pkg/systemd/services.jsx, commit dab5c727, LGPL-2.1-or-later), which
// listens for the Reloading D-Bus signal; no code was copied from it.
type UnitFileCache struct {
	mu    sync.Mutex
	gen   uint64 // raised by Invalidate; a read that began earlier is not kept
	entry *unitFileEntry
	now   func() time.Time // tests; nil = time.Now
}

type unitFileEntry struct {
	stamp   string
	at      time.Time
	version string
	files   map[string]rawUnitFile // never modified after it is stored
}

type systemctlRun func(ctx context.Context, args ...string) (runner.Result, error)

func (c *UnitFileCache) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

// Invalidate drops the kept list and stops reads already in progress from
// keeping theirs. The server calls it after every apply, whatever its outcome.
func (c *UnitFileCache) Invalidate() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gen++
	c.entry = nil
}

// get returns the systemd version line and the unit files by name. A failed
// read returns no files, is not kept, and never falls back to an older list.
// A nil cache always reads.
func (c *UnitFileCache) get(ctx context.Context, run systemctlRun) (string, map[string]rawUnitFile) {
	if c == nil {
		version, files, _ := readUnitFiles(ctx, run)
		return version, files
	}
	c.mu.Lock()
	gen := c.gen
	c.mu.Unlock()
	// Read before the list: a reload in between leaves an old stamp on a newer
	// list, which costs one extra read, never a stale answer.
	stamp, at := loadStamp(ctx, run), c.clock()
	c.mu.Lock()
	if e := c.entry; e != nil && stamp != "" && e.stamp == stamp && at.Sub(e.at) < unitFilesMaxAge {
		c.mu.Unlock()
		return e.version, e.files
	}
	c.mu.Unlock()

	version, files, ok := readUnitFiles(ctx, run)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gen != gen {
		return version, files
	}
	// This read is newer than whatever was kept, so nothing older may be
	// served after it, also when it cannot be kept itself.
	c.entry = nil
	if ok && stamp != "" && len(files) <= maxUnits {
		c.entry = &unitFileEntry{stamp: stamp, at: at, version: version, files: files}
	}
	return version, files
}

func readUnitFiles(ctx context.Context, run systemctlRun) (version string, files map[string]rawUnitFile, ok bool) {
	if v, err := run(ctx, "--version"); err == nil {
		version = clean(strings.SplitN(string(v.Stdout), "\n", 2)[0], 80)
	}
	uf, err := run(ctx, "list-unit-files", "--output=json", "--no-pager", "--type="+unitTypes)
	if err != nil || uf.ExitCode != 0 {
		return version, nil, false
	}
	files, err = ParseListUnitFiles(uf.Stdout)
	return version, files, err == nil && version != ""
}

// loadStamp identifies systemd's last load of its unit files. UnitsLoadTimestamp
// moves on every daemon-reload and is 0 until the first one on some versions
// (Debian 13, systemd 257), so 0 is a valid value. "" means systemd did not
// report both properties, and the list is then read every time.
func loadStamp(ctx context.Context, run systemctlRun) string {
	res, err := run(ctx, "show", "--property=UnitsLoadStartTimestampMonotonic", "--property=UnitsLoadTimestampMonotonic")
	if err != nil || res.ExitCode != 0 {
		return ""
	}
	props := map[string]string{}
	for _, l := range strings.Split(string(res.Stdout), "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(l), "="); ok {
			props[k] = v
		}
	}
	boot, load := props["UnitsLoadStartTimestampMonotonic"], props["UnitsLoadTimestampMonotonic"]
	if boot == "" || boot == "0" || load == "" {
		return ""
	}
	return boot + "/" + load
}
