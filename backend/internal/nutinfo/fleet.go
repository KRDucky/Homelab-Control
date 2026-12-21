// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package nutinfo

import "time"

// Feed describes one explicit host-to-UPS relationship. IndependentGroup
// is an operator assertion about physically independent supplies.
type Feed struct {
	Host, UPS, Role, IndependentGroup string
}

type Device struct {
	Current   Snapshot
	Policy    Policy
	History   History
	Workloads []Workload
}

type Fleet struct {
	Devices map[string]Decision
	Feeds   []Feed
}

// EvaluateFleet retains per-device decisions. No feed, even a declared
// redundant supply, can cancel another device's critical signal.
func EvaluateFleet(now time.Time, devices []Device, feeds []Feed) (Fleet, error) {
	if len(devices) > 32 || len(feeds) > 256 {
		return Fleet{}, ErrLimit
	}
	result := Fleet{Devices: make(map[string]Decision, len(devices))}
	for _, dev := range devices {
		id := dev.Current.ID
		if _, duplicate := result.Devices[id]; duplicate || !validID(id) {
			return Fleet{}, ErrInvalid
		}
		result.Devices[id] = Evaluate(dev.Current, now, dev.Policy, dev.History, dev.Workloads)
	}
	seen := map[[2]string]bool{}
	for _, f := range feeds {
		pair := [2]string{f.Host, f.UPS}
		if !validID(f.Host) || !validID(f.UPS) || seen[pair] || f.IndependentGroup != "" && !validID(f.IndependentGroup) {
			return Fleet{}, ErrInvalid
		}
		if _, ok := result.Devices[f.UPS]; !ok {
			return Fleet{}, ErrInvalid
		}
		switch f.Role {
		case "standalone", "primary", "secondary":
		default:
			return Fleet{}, ErrInvalid
		}
		seen[pair] = true
	}
	result.Feeds = append([]Feed(nil), feeds...)
	return result, nil
}
