// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package capacity

import (
	"fmt"
	"math"
	"slices"
)

// TierRole specifies durable placement or a separate ZFS log. L2ARC is
// a read cache and belongs in Setup.Cache, never in a durable tier.
type TierRole string

const (
	FastData        TierRole = "fast-data"
	SLOG            TierRole = "zfs/slog"
	SpecialMetadata TierRole = "zfs/special"
	// ZFSSingle is allowed only on a log or special vdev.
	ZFSSingle Profile = "zfs/single"
)

// Tier is a dedicated allocation group. SmallBlockBytes models a proposed
// per-dataset special_small_blocks threshold. Zero means metadata only.
type Tier struct {
	Role            TierRole
	Group           Group
	SmallBlockBytes uint64
}

// Setup combines a backing layout, optional pool-wide cache and separate
// tiers. Every slot must appear exactly once across all roles.
type Setup struct {
	Data  Layout
	Cache *SSDCache
	Tiers []Tier
}

// Totals partitions physical bytes by purpose. Only DataBytes is ordinary
// usable storage. SpecialBytes holds persistent ZFS allocations.
type Totals struct {
	RawBytes         uint64
	DataBytes        uint64
	RedundancyBytes  uint64
	UnavailableBytes uint64
	CacheBytes       uint64
	ReservedBytes    uint64
	LogBytes         uint64
	SpecialBytes     uint64
}

// TierResult describes one tier in input order.
type TierResult struct {
	GroupResult
	Role            TierRole
	SmallBlockBytes uint64
	Placement       string
}

// SetupResult retains the independent capacity and failure domains.
// DataFailures includes special vdevs and fast data but excludes logs,
// transient dirty cache contents and the availability of cache metadata.
type SetupResult struct {
	Estimated bool
	Totals
	Data         Result
	Cache        CacheResult
	Tiers        []TierResult
	DataFailures int
}

// CalculateSetup validates all roles and accounts for each SSD once.
// As in Calculate, a successful result is an estimate, never a readiness check.
func CalculateSetup(s Setup) (SetupResult, error) {
	if len(s.Data) > MaxGroups || len(s.Tiers) > MaxGroups-len(s.Data) {
		return SetupResult{}, ErrLimit
	}
	data, err := Calculate(s.Data)
	if err != nil {
		return SetupResult{}, err
	}
	r := SetupResult{Estimated: true, Data: data, DataFailures: data.Failures, Tiers: make([]TierResult, len(s.Tiers))}
	r.Totals = Totals{RawBytes: data.RawBytes,
		DataBytes: data.UsableBytes, RedundancyBytes: data.RedundancyBytes, UnavailableBytes: data.UnavailableBytes}
	ids := make(map[string]bool)
	for _, g := range s.Data {
		for _, d := range g.Drives {
			ids[d.ID] = true
		}
	}
	profile := s.Data[0].Profile
	// A dataset policy applies to the allocation class as a whole.
	var special *Tier
	for i, t := range s.Tiers {
		if t.Role == SpecialMetadata {
			if special != nil && special.SmallBlockBytes != t.SmallBlockBytes {
				return SetupResult{}, fmt.Errorf("%w: inconsistent small-block policy across special vdevs", ErrInvalid)
			}
			special = &s.Tiers[i]
		}
		if len(t.Group.Drives) > MaxDrives-len(ids) {
			return SetupResult{}, ErrLimit
		}
		for _, d := range t.Group.Drives {
			if !validID(d.ID) || ids[d.ID] || d.Bytes == 0 || d.Parity {
				return SetupResult{}, fmt.Errorf("%w: tier %d needs unique positive non-parity slots", ErrInvalid, i)
			}
			ids[d.ID] = true
		}
		tr, err := estimateTier(profile, data.Failures, t)
		if err != nil {
			return SetupResult{}, fmt.Errorf("tier %d: %w", i, err)
		}
		if tr.RawBytes > math.MaxUint64-r.RawBytes {
			return SetupResult{}, ErrOverflow
		}
		r.Tiers[i] = tr
		r.RawBytes += tr.RawBytes
		r.RedundancyBytes += tr.RedundancyBytes
		r.UnavailableBytes += tr.UnavailableBytes
		if t.Role != SLOG {
			r.DataFailures = min(r.DataFailures, tr.Failures)
		}
		switch t.Role {
		case FastData:
			r.DataBytes += tr.UsableBytes
		case SLOG:
			r.LogBytes += tr.UsableBytes
		case SpecialMetadata:
			r.SpecialBytes += tr.UsableBytes
		}
	}
	if s.Cache != nil {
		if len(s.Cache.Devices) > MaxDrives-len(ids) {
			return SetupResult{}, ErrLimit
		}
		r.Cache, err = estimateCache(profile, *s.Cache, ids, r.RawBytes)
		if err != nil {
			return SetupResult{}, err
		}
		r.RawBytes += r.Cache.RawBytes
		r.CacheBytes = r.Cache.BudgetBytes
		r.ReservedBytes = r.Cache.ReservedBytes
	}
	return r, nil
}

func isMD(p Profile) bool {
	return p == MDRAID0 || p == MDRAID1 || p == MDRAID5 || p == MDRAID6 || p == MDRAID10
}

func estimateTier(p Profile, failures int, t Tier) (TierResult, error) {
	g := t.Group
	r := TierResult{Role: t.Role, SmallBlockBytes: t.SmallBlockBytes}
	if t.SmallBlockBytes != 0 {
		n := t.SmallBlockBytes
		if t.Role != SpecialMetadata || n < 512 || n > 16<<20 || n&(n-1) != 0 {
			return TierResult{}, fmt.Errorf("%w: special block threshold must be a supported power of two", ErrInvalid)
		}
	}
	switch t.Role {
	case FastData:
		switch {
		case p == LVMLinear && g.Profile == LVMLinear:
			r.Placement = "Use a dedicated fast LV with explicit PV placement. Migrate selected extents only after checking free space."
		case isMD(p) && isMD(g.Profile):
			r.Placement = "Use a separate SSD array and filesystem. Choose mount points and migrate selected data explicitly."
		case isZFS(p) && isZFS(g.Profile):
			r.Placement = "Use a separate fast pool for selected datasets. Adding a normal vdev to the same pool does not pin hot data."
		default:
			return TierResult{}, ErrUnsupported
		}
	case SLOG, SpecialMetadata:
		if !isZFS(p) || (g.Profile != ZFSSingle && g.Profile != ZFSMirror) {
			return TierResult{}, ErrUnsupported
		}
	default:
		return TierResult{}, ErrUnsupported
	}
	if g.Profile == ZFSSingle {
		if len(g.Drives) != 1 {
			return TierResult{}, ErrInvalid
		}
		size := g.Drives[0].Bytes
		r.GroupResult = GroupResult{Profile: ZFSSingle, Capacity: Capacity{RawBytes: size, UsableBytes: size}, Protection: "Single device without redundancy.", Warning: "No replica of this device."}
	} else {
		var err error
		r.GroupResult, err = calculateGroup(g)
		if err != nil {
			return TierResult{}, err
		}
	}
	switch t.Role {
	case SLOG:
		r.Placement = "Separate intent log for synchronous writes only. Size for outstanding synchronous traffic and verify latency, endurance and power-loss protection."
		r.Replacement = "Verify pool health and log redundancy. Follow supported log replacement procedures and verify recovery before relying on the new device."
		r.Expansion = "Additional log capacity does not increase usable storage or cache asynchronous writes."
		if r.Failures == 0 {
			r.Warning = "An unmirrored log failure combined with a crash can lose recently acknowledged synchronous writes."
		}
	case SpecialMetadata:
		r.Placement = "Persistent metadata and indirect blocks. Reserve headroom for growth and spillover to normal vdevs."
		if t.SmallBlockBytes != 0 {
			r.Placement += " Verify feature and record-size limits before opting datasets into small-block placement. Existing blocks need rewriting to move."
		}
		r.Replacement = "Losing this vdev can lose the pool. Verify backups and health, replace members safely and complete each resilver."
		r.Expansion = "Plan a redundant special vdev or expand existing members. Verify support before assuming removal or migration is possible."
		if r.Failures < failures {
			r.Warning = "Special vdev redundancy is below the backing pool tolerance. Its loss can destroy the entire pool."
		}
	}
	return r, nil
}

// SetupStage gives the post-replacement budgets. Compare the affected
// budget with the previous stage, even when ordinary data gain is zero.
type SetupStage struct {
	Replacement   Replacement
	PreviousBytes uint64
	Totals        Totals
	DataGainBytes uint64
}

// SetupPlan includes the initial placement requirements and ordered changes.
type SetupPlan struct {
	Initial SetupResult
	Stages  []SetupStage
}

// SimulateSetup models same-role replacements across data, cache and tiers.
// Reservations and placement policies stay fixed. Revalidate the complete
// stack at each step so that transient overflows or invalid roles block it.
func SimulateSetup(s Setup, steps []Replacement) (SetupPlan, error) {
	if len(steps) > MaxStages {
		return SetupPlan{}, ErrLimit
	}
	initial, err := CalculateSetup(s)
	if err != nil {
		return SetupPlan{}, err
	}
	plan := SetupPlan{Initial: initial, Stages: make([]SetupStage, 0, len(steps))}
	if len(steps) == 0 {
		return plan, nil
	}
	// Only the cloned size fields are mutable. Build an index once so
	// repeated replacements observe the previous size of the same slot.
	sizes := make(map[string]*uint64)
	clone := func(g Group) Group {
		g.Drives = slices.Clone(g.Drives)
		for i, d := range g.Drives {
			sizes[d.ID] = &g.Drives[i].Bytes
		}
		return g
	}
	s.Data = slices.Clone(s.Data)
	for i, g := range s.Data {
		s.Data[i] = clone(g)
	}
	s.Tiers = slices.Clone(s.Tiers)
	for i, t := range s.Tiers {
		s.Tiers[i].Group = clone(t.Group)
	}
	if s.Cache != nil {
		c := *s.Cache
		c.Devices = slices.Clone(c.Devices)
		for i, d := range c.Devices {
			sizes[d.ID] = &c.Devices[i].Bytes
		}
		s.Cache = &c
	}
	prev := initial.Totals
	for i, u := range steps {
		if !validID(u.ID) || sizes[u.ID] == nil || u.Bytes == 0 {
			return SetupPlan{}, fmt.Errorf("stage %d: %w", i+1, ErrInvalid)
		}
		slot := sizes[u.ID]
		old := *slot
		if u.Bytes < old {
			return SetupPlan{}, fmt.Errorf("stage %d: %w", i+1, ErrUnsupported)
		}
		*slot = u.Bytes
		next, err := CalculateSetup(s)
		if err != nil {
			return SetupPlan{}, fmt.Errorf("stage %d: %w", i+1, err)
		}
		plan.Stages = append(plan.Stages, SetupStage{Replacement: u, PreviousBytes: old, Totals: next.Totals, DataGainBytes: next.DataBytes - prev.DataBytes})
		prev = next.Totals
	}
	return plan, nil
}
