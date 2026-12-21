// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package capacity

import (
	"fmt"
	"math"
)

// CacheKind identifies one cache layer for the entire backing layout.
type CacheKind string

const (
	L2ARC        CacheKind = "zfs/l2arc"
	DMCache      CacheKind = "lvm2/dm-cache"
	DMWritecache CacheKind = "lvm2/dm-writecache"
	MDJournal    CacheKind = "mdadm/journal"
	Bcache       CacheKind = "bcache"
)

// CacheMode is explicit. No mode or write policy is inferred.
type CacheMode string

const (
	ReadOnly     CacheMode = "read-only"
	WriteThrough CacheMode = "write-through"
	WriteBack    CacheMode = "write-back"
)

// SSD is a dedicated cache slot. ReservedBytes is a caller-supplied
// allowance for metadata, alignment and spare space on this device.
type SSD struct {
	ID            string
	Bytes         uint64
	ReservedBytes uint64
}

// SSDCache applies to the pool, linear LV or entire assembled md array.
// Multiple independent SSDs are modeled only for L2ARC.
type SSDCache struct {
	Kind    CacheKind
	Mode    CacheMode
	Devices []SSD
}

// CacheResult accounts for cache storage separately from backing capacity.
// BudgetBytes is an upper bound, not a predicted working set or performance.
type CacheResult struct {
	Kind            CacheKind
	Mode            CacheMode
	RawBytes        uint64
	ReservedBytes   uint64
	BudgetBytes     uint64
	DirtyDataAtRisk bool
	Requirements    string
	Warning         string
}

func estimateCache(profile Profile, c SSDCache, ids map[string]bool, backing uint64) (CacheResult, error) {
	if len(c.Devices) == 0 || c.Mode == "" || c.Kind == "" {
		return CacheResult{}, fmt.Errorf("%w: specify cache kind, mode and SSDs", ErrInvalid)
	}
	if c.Kind != L2ARC && len(c.Devices) != 1 {
		return CacheResult{}, fmt.Errorf("%w: only L2ARC accepts multiple cache SSDs", ErrUnsupported)
	}
	requirements, err := cacheRequirements(profile, c.Kind, c.Mode)
	if err != nil {
		return CacheResult{}, err
	}
	r := CacheResult{Kind: c.Kind, Mode: c.Mode, Requirements: requirements}
	for i, d := range c.Devices {
		if !validID(d.ID) || ids[d.ID] || d.ReservedBytes >= d.Bytes {
			return CacheResult{}, fmt.Errorf("%w: cache SSD %d needs a unique ID and positive space after reserves", ErrInvalid, i)
		}
		ids[d.ID] = true
		if d.Bytes > math.MaxUint64-backing-r.RawBytes {
			return CacheResult{}, ErrOverflow
		}
		r.RawBytes += d.Bytes
		r.ReservedBytes += d.ReservedBytes
	}
	r.BudgetBytes = r.RawBytes - r.ReservedBytes
	if c.Mode == WriteBack {
		r.DirtyDataAtRisk = true
		r.Warning = "Failure of this SSD can lose acknowledged dirty writes even with redundant backing drives. Verify power-loss protection, backups and safe flushing."
	}
	return r, nil
}

func cacheRequirements(p Profile, k CacheKind, mode CacheMode) (string, error) {
	writeMode := mode == WriteThrough || mode == WriteBack
	switch k {
	case L2ARC:
		if isZFS(p) && mode == ReadOnly {
			return "Pool-wide secondary read cache. Check ARC memory headroom and workload locality. Replace or add cache devices explicitly and allow warm-up. No SLOG or data vdev capacity.", nil
		}
	case DMCache:
		if p == LVMLinear && writeMode {
			return "Verify dm-cache support, fast extents and cache metadata in the VG. Flush, detach safely and provision the replacement cache before reattaching.", nil
		}
	case DMWritecache:
		if p == LVMLinear && mode == WriteBack {
			return "Verify dm-writecache support, block size compatibility, fast LV and RAM requirements. Drain writes and detach safely before replacing the write cache.", nil
		}
	case MDJournal:
		if (p == MDRAID5 || p == MDRAID6) && writeMode {
			return "Dedicated md parity journal. Check kernel, mdadm and array metadata compatibility. Quiesce and drain the journal before planned replacement. Verify journal mode after restart.", nil
		}
	case Bcache:
		if isMD(p) && writeMode {
			return "Separate bcache layer above the assembled md array. Check backing format and boot assembly. Existing data may need migration. Flush and detach safely before replacement.", nil
		}
	}
	return "", fmt.Errorf("%w: cache kind, mode and backing profile are incompatible", ErrUnsupported)
}
