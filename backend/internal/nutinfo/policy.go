// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package nutinfo

import (
	"math"
	"slices"
	"strings"
	"time"
)

type Action string

const (
	Continue         Action = "continue"
	Notify           Action = "notify"
	Conserve         Action = "conserve"
	StopSelected     Action = "stop-selected"
	DeferMaintenance Action = "defer-maintenance"
	Prepare          Action = "prepare-shutdown"
	Critical         Action = "request-critical-handling"
	Recover          Action = "permit-recovery"
)

// Timeout must be positive. Zero duration triggers are disabled. A reported
// empty battery or zero runtime always warrants attention on battery.
type Policy struct {
	Timeout, Stabilize, ConserveAfter, PrepareAfter time.Duration
	PrepareCharge                                   float64
	PrepareRuntime, ShutdownBudget                  time.Duration
}

type History struct {
	Previous       *Snapshot
	Outage, Stable time.Duration
	Recovering     bool
}

type Workload struct {
	ID, Kind     string
	Nonessential bool
	Priority     int
}

type State struct {
	Utility                                                                       string
	Communication                                                                 Link
	Fresh, RuntimeAvailable, OnBattery, Low, High, Replace, Charging, Discharging bool
	Bypass, Calibration, Offline, Overload, Trimming, Boosting, Forced            bool
	CriticalSignal, Uncertain                                                     bool
}

type Decision struct {
	State    State
	Actions  []Action
	Findings []Finding
	Selected []string
	// Carry Next into the next call for this device.
	Next History
}

func (p Policy) valid() bool {
	return p.Timeout > 0 && p.Stabilize >= 0 && p.ConserveAfter >= 0 && p.PrepareAfter >= 0 && p.PrepareRuntime >= 0 && p.ShutdownBudget >= 0 &&
		!math.IsNaN(p.PrepareCharge) && p.PrepareCharge >= 0 && p.PrepareCharge <= 100
}

func normalize(s Snapshot, now time.Time, timeout time.Duration) State {
	x := State{Utility: "unknown", Communication: s.Communication,
		Fresh:            !s.At.IsZero() && !now.Before(s.At) && now.Sub(s.At) < timeout,
		RuntimeAvailable: s.RuntimeSeconds.Available, OnBattery: s.Has("OB"), Low: s.Has("LB"), High: s.Has("HB"), Replace: s.Has("RB"),
		Charging: s.Has("CHRG"), Discharging: s.Has("DISCHRG"), Bypass: s.Has("BYPASS"), Calibration: s.Has("CAL"),
		Offline: s.Has("OFF"), Overload: s.Has("OVER"), Trimming: s.Has("TRIM"), Boosting: s.Has("BOOST"), Forced: s.Has("FSD")}
	if x.Communication == "" {
		x.Communication = Unknown
	}
	if !x.Fresh && !s.At.IsZero() && timeout > 0 && now.Sub(s.At) >= timeout {
		x.Communication = Lost
	}
	if s.DriverState == "reconnect.trying" || s.DriverState == "reconnect.wait" {
		x.Communication = Lost
	}
	online := s.Has("OL")
	switch {
	case online && !x.OnBattery:
		x.Utility = "online"
	case !online && x.OnBattery:
		x.Utility = "on-battery"
	}
	x.CriticalSignal = x.Forced || x.OnBattery && x.Low
	x.Uncertain = x.Utility == "unknown" || len(s.UnknownFlags) > 0 || len(s.Issues) > 0 || !x.Fresh || x.Communication != Connected ||
		x.Charging && x.Discharging || x.High && x.Low || x.Trimming && x.Boosting
	return x
}

func (d *Decision) add(a Action) {
	if !slices.Contains(d.Actions, a) {
		d.Actions = append(d.Actions, a)
	}
}

func addDuration(base, step time.Duration) time.Duration {
	if base > math.MaxInt64-step {
		return math.MaxInt64
	}
	return base + step
}

// Evaluate is a pure, per-device advisory decision. Snapshot inputs must
// come from Parse or ParseVariables. No workload can veto a critical signal.
func Evaluate(s Snapshot, now time.Time, p Policy, h History, work []Workload) Decision {
	x := normalize(s, now, p.Timeout)
	d := Decision{State: x, Findings: slices.Clone(s.Issues)}
	note := func(level, code, evidence, response string, inferred bool) {
		d.Findings = append(d.Findings, Finding{level, code, s.ID, evidence, response, inferred})
	}
	prev := h.Previous
	invalid := !p.valid() || h.Outage < 0 || h.Stable < 0 || h.Stable > 0 && h.Outage > 0 ||
		prev != nil && (prev.ID != s.ID || prev.At.After(s.At))
	if invalid {
		note("error", "invalid-policy-or-history", "policy or sample ordering", "Correct inputs before resuming.", false)
		prev = nil
		h = History{}
	}
	if !x.Fresh {
		note("warning", "stale", "observation timestamp", "Obtain a fresh snapshot.", true)
	}
	if x.Communication == Unknown {
		note("warning", "communication-unknown", "missing link evidence", "Verify monitoring connectivity.", false)
	} else if x.Communication != Connected {
		note("warning", "communication-loss", "link state or timeout", "Check driver and monitoring connectivity.", s.Communication != Lost)
	}
	if len(s.Flags) == 0 || len(s.UnknownFlags) > 0 || x.Utility == "unknown" {
		note("warning", "unknown-status", "ups.status", "Check driver status vocabulary.", false)
	}
	if x.OnBattery && s.Has("OL") || x.Charging && x.Discharging || x.Low && x.High || x.Trimming && x.Boosting || x.Offline && s.Has("OL") {
		x.Uncertain = true
		note("warning", "conflicting-status", "ups.status", "Verify inconsistent telemetry.", false)
	}
	d.State = x
	if x.OnBattery && !x.Calibration {
		note("warning", "utility-failure", "OB", "Confirm utility supply and remaining runtime.", true)
	}
	if x.Low {
		note("warning", "low-battery", "LB", "Check reserve immediately.", false)
	}
	if x.Replace {
		note("warning", "replace-battery", "RB", "Schedule battery service.", false)
	}
	if x.Overload {
		note("error", "overload", "OVER", "Review connected load immediately.", false)
	}
	if x.Offline {
		note("error", "offline", "OFF", "Check UPS output.", false)
	}
	if x.Bypass || x.Calibration || x.Discharging && !x.OnBattery {
		note("warning", "limited-protection", "ups.status", "Verify operating mode and protection.", true)
	}
	if !x.RuntimeAvailable {
		note("info", "runtime-missing", "battery.runtime", "Verify shutdown margin independently.", false)
	}

	outage := h.Outage
	stable := h.Stable
	recovering := h.Recovering || outage > 0 || stable > 0
	lastBattery := x.OnBattery
	lastAt := s.At
	if prev != nil {
		if s.Communication != Connected && prev.Has("OB") {
			lastAt = prev.At
			lastBattery = true
		}
		gap := s.At.Sub(prev.At)
		before := normalize(*prev, s.At, p.Timeout)
		if !before.safeUtility() {
			recovering = true
			stable = 0
		} else if !s.At.Equal(prev.At) {
			stable = addDuration(stable, gap)
		}
		if x.OnBattery && prev.Has("OB") {
			outage = addDuration(outage, gap)
		} else if x.OnBattery {
			outage = 0
		}
	}
	critical := x.CriticalSignal
	if critical {
		signal := "OB LB"
		if x.Forced {
			signal = "FSD"
		}
		note("critical", "nut-critical", signal, "Follow independent NUT shutdown handling immediately.", false)
	}
	if lastBattery && !lastAt.IsZero() && p.Timeout > 0 && now.Sub(lastAt) >= p.Timeout {
		critical = true
		note("critical", "battery-timeout", "last known battery operation and timeout", "Escalate lost battery telemetry immediately.", true)
	}
	prepare := x.Offline || x.Overload || x.Low && x.Utility != "online"
	conserve := false
	if x.OnBattery {
		if p.ConserveAfter > 0 && outage >= p.ConserveAfter {
			conserve = true
			note("warning", "outage-conservation", "outage duration", "Reduce discretionary load.", true)
		}
		if p.PrepareAfter > 0 && outage >= p.PrepareAfter {
			prepare = true
			note("warning", "outage-threshold", "outage duration", "Prepare orderly shutdown.", true)
		}
		if x.Fresh && x.Communication == Connected {
			if s.ChargePercent.Available && s.ChargePercent.Value <= p.PrepareCharge {
				prepare = true
				note("warning", "charge-threshold", "battery.charge", "Prepare orderly shutdown.", true)
			}
			if x.RuntimeAvailable {
				seconds := s.RuntimeSeconds.Value
				if p.PrepareRuntime > 0 && seconds <= p.PrepareRuntime.Seconds() {
					prepare = true
					note("warning", "runtime-threshold", "battery.runtime", "Prepare orderly shutdown.", true)
				}
				if seconds == 0 || p.ShutdownBudget > 0 && seconds <= p.ShutdownBudget.Seconds() {
					critical = true
					note("critical", "insufficient-runtime", "battery.runtime versus shutdown budget", "Escalate immediately without waiting for workloads.", true)
				}
			}
		}
	}
	if x.Utility == "online" && x.Communication == Connected && x.Fresh {
		outage = 0
	}
	d.Next = History{Previous: &s, Outage: outage, Recovering: true}
	if s.Communication != Connected && prev != nil && prev.Has("OB") {
		d.Next.Previous = prev
		d.Next.Outage = h.Outage
	}
	if critical {
		d.Actions = []Action{Critical, Notify, DeferMaintenance}
	} else if invalid || !x.safeUtility() {
		d.Actions = []Action{Notify, DeferMaintenance}
		if prepare {
			d.add(Prepare)
		}
		if conserve && !invalid && !x.Uncertain && !x.Bypass && !x.Calibration && !x.Offline {
			d.add(Conserve)
		}
	} else if recovering && stable < p.Stabilize {
		d.Next.Stable = stable
		d.Actions = []Action{DeferMaintenance}
		note("info", "stabilizing", "utility recovery interval", "Wait for uninterrupted healthy observations.", true)
	} else {
		d.Next.Recovering = false
		if recovering {
			d.add(Recover)
		} else {
			d.add(Continue)
		}
	}
	if len(work) > MaxWorkloads {
		note("warning", "workload-limit", "workload count", "Supply a smaller inventory.", false)
		d.add(Notify)
	} else if critical || prepare || x.OnBattery {
		d.consider(work, slices.Contains(d.Actions, Conserve) && !prepare)
	}
	return d
}

func (x State) safeUtility() bool {
	return x.Utility == "online" && !x.Uncertain && !x.CriticalSignal && !x.Low && !x.Replace && !x.Offline && !x.Overload && !x.Bypass && !x.Calibration && !x.Discharging
}

const MaxWorkloads = 256

func (d *Decision) consider(work []Workload, selectable bool) {
	var candidates []Workload
	seen := map[string]bool{}
	for _, w := range work {
		if !validID(w.ID) || seen[w.ID] {
			d.Findings = append(d.Findings, Finding{"warning", "ambiguous-workload", d.Next.Previous.ID, "inventory", "Verify unique workload identifiers.", false})
			selectable = false
			continue
		}
		seen[w.ID] = true
		response := "Review shutdown dependencies."
		switch w.Kind {
		case "zfs-resilver", "zfs-scrub", "mdadm-rebuild", "btrfs-balance", "snapraid-sync", "backup":
			response = "Record progress and verify integrity after recovery. Never wait for completion."
		case "database":
			response = "Account for orderly database flush time."
		case "vm":
			response = "Account for guest shutdown time."
		case "share":
			response = "Account for open network clients."
		case "container":
			if w.Nonessential {
				candidates = append(candidates, w)
			}
		default:
			continue
		}
		d.Findings = append(d.Findings, Finding{"info", "shutdown-consideration", w.ID, w.Kind, response, false})
	}
	if selectable && len(candidates) > 0 {
		slices.SortFunc(candidates, func(a, b Workload) int {
			if a.Priority < b.Priority {
				return -1
			}
			if a.Priority > b.Priority {
				return 1
			}
			return strings.Compare(a.ID, b.ID)
		})
		for _, w := range candidates {
			d.Selected = append(d.Selected, w.ID)
		}
		d.add(StopSelected)
	}
}
