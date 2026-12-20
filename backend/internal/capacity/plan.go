// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package capacity

import (
	"fmt"
	"math"
	"slices"
)

// Replacement models one same-slot drive swap. It cannot change roles,
// membership, parity level or vdev topology. Shrinks are unsupported.
type Replacement struct {
	ID    string
	Bytes uint64
}

// Stage describes an estimated steady state after all required work.
// GroupIndex indexes the original Layout. Capacity refers to the entire
// layout. Group describes only the affected group after this replacement.
type Stage struct {
	Replacement   Replacement
	PreviousBytes uint64
	GroupIndex    int
	Group         GroupResult
	Capacity      Capacity
	GainBytes     uint64
	Warning       string
}

// Plan contains no executable steps. All stage capacities are estimates.
type Plan struct {
	Initial Result
	Stages  []Stage
}

// Simulate evaluates replacements in order without changing the input.
// A blocked stage returns a zero plan and its one-based stage number in
// the wrapped error. No later step can justify an invalid intermediate state.
func Simulate(layout Layout, upgrades []Replacement) (Plan, error) {
	if len(upgrades) > MaxStages {
		return Plan{}, ErrLimit
	}
	initial, err := Calculate(layout)
	if err != nil {
		return Plan{}, err
	}
	plan := Plan{Initial: initial, Stages: make([]Stage, 0, len(upgrades))}
	if len(upgrades) == 0 {
		return plan, nil
	}
	// Clone a group only on its first change. Slot names and roles are
	// immutable, so subsequent estimates need no new identity map.
	groups := slices.Clone(layout)
	latest := slices.Clone(initial.Groups)
	var copied [MaxGroups]bool
	total := initial.Capacity
	for i, u := range upgrades {
		stage, err := replace(groups, latest, &copied, total, u)
		if err != nil {
			return Plan{}, fmt.Errorf("stage %d: %w", i+1, err)
		}
		total = stage.Capacity
		plan.Stages = append(plan.Stages, stage)
	}
	return plan, nil
}

func replace(groups Layout, latest []GroupResult, copied *[MaxGroups]bool, total Capacity, u Replacement) (Stage, error) {
	if !validID(u.ID) || u.Bytes == 0 {
		return Stage{}, ErrInvalid
	}
	for i, g := range groups {
		for j, d := range g.Drives {
			if d.ID != u.ID {
				continue
			}
			if u.Bytes < d.Bytes {
				return Stage{}, fmt.Errorf("%w: shrinking slot %q", ErrUnsupported, d.ID)
			}
			delta := u.Bytes - d.Bytes
			if delta > math.MaxUint64-total.RawBytes {
				return Stage{}, ErrOverflow
			}
			if !copied[i] {
				groups[i].Drives = slices.Clone(g.Drives)
				copied[i] = true
			}
			groups[i].Drives[j].Bytes = u.Bytes
			after, err := calculateGroup(groups[i])
			if err != nil {
				return Stage{}, err
			}
			before := latest[i]
			latest[i] = after
			total.RawBytes += delta
			total.UsableBytes = total.UsableBytes - before.UsableBytes + after.UsableBytes
			total.RedundancyBytes = total.RedundancyBytes - before.RedundancyBytes + after.RedundancyBytes
			total.UnavailableBytes = total.UnavailableBytes - before.UnavailableBytes + after.UnavailableBytes
			stage := Stage{Replacement: u, PreviousBytes: d.Bytes, GroupIndex: i, Group: after, Capacity: total, GainBytes: after.UsableBytes - before.UsableBytes}
			if stage.GainBytes == 0 {
				stage.Warning = "No usable capacity gain at this stage."
			}
			return stage, nil
		}
	}
	return Stage{}, fmt.Errorf("%w: unknown slot %q", ErrInvalid, u.ID)
}
