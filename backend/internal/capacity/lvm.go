// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package capacity

import (
	"math"
	"slices"
)

const (
	LVMRAID0   Profile = "lvm2/raid0"
	LVMRAID1   Profile = "lvm2/raid1"
	LVMRAID4   Profile = "lvm2/raid4"
	LVMRAID5   Profile = "lvm2/raid5"
	LVMRAID6   Profile = "lvm2/raid6"
	LVMRAID10  Profile = "lvm2/raid10"
	LVMStriped Profile = "lvm2/striped"
)

// LVMPV describes free space after PV headers and existing allocations.
// Excluded PVs contribute to VG free space only.
type LVMPV struct {
	ID        string
	FreeBytes uint64
	Excluded  bool
}

// LVMLayout describes a new LV. Images counts all physical legs, including
// parity and all copies. RAID10 uses two copies per stripe.
type LVMLayout struct {
	Profile Profile
	Images  int
	PEBytes uint64
	Alloc   string // explicit effective policy: normal or anywhere
	PVs     []LVMPV
}

type LVMCapacity struct {
	VGFreePE    uint64
	AllocatedPE uint64 // total physical cost, including metadata and redundancy
	MetadataPE  uint64
	UsablePE    uint64 // logical extents
	UsableBytes uint64
}

// CalculateLVM estimates one fixed-width layout. See lvcreate(8), --alloc:
// normal models one distinct PV per whole leg, choosing the largest eligible
// PVs. Anywhere gives a pooled upper bound allowing split and co-located
// legs, with no assurance of independent failure domains. Neither simulates
// allocator search order, fragmentation or extension of an existing LV.
// A valid layout that cannot fit returns VG free space and zero allocation.
func CalculateLVM(l LVMLayout) (LVMCapacity, error) {
	if len(l.PVs) > MaxDrives || l.Images > MaxDrives {
		return LVMCapacity{}, ErrLimit
	}
	if l.PEBytes == 0 || len(l.PVs) == 0 || l.Images < 2 {
		return LVMCapacity{}, ErrInvalid
	}
	width := uint64(l.Images)
	data, meta, err := lvmGeometry(l.Profile, width)
	if err != nil {
		return LVMCapacity{}, err
	}

	seen := make(map[string]bool, len(l.PVs))
	free := make([]uint64, 0, len(l.PVs))
	var result LVMCapacity
	var eligible uint64
	for _, pv := range l.PVs {
		if !validID(pv.ID) || seen[pv.ID] {
			return LVMCapacity{}, ErrInvalid
		}
		seen[pv.ID] = true
		pe := pv.FreeBytes / l.PEBytes
		if pe > math.MaxUint64/l.PEBytes-result.VGFreePE {
			return LVMCapacity{}, ErrOverflow
		}
		result.VGFreePE += pe
		if !pv.Excluded {
			free = append(free, pe)
			eligible += pe
		}
	}

	var leg uint64
	switch l.Alloc {
	case "normal":
		if len(free) < l.Images {
			return result, nil
		}
		slices.Sort(free)
		leg = free[len(free)-l.Images]
	case "anywhere":
		leg = eligible / width
	default:
		return LVMCapacity{}, ErrUnsupported
	}
	if leg <= meta {
		return result, nil
	}
	// width * leg is bounded by VGFreePE, already checked in bytes.
	result.AllocatedPE = width * leg
	result.MetadataPE = width * meta
	result.UsablePE = data * (leg - meta)
	result.UsableBytes = result.UsablePE * l.PEBytes
	return result, nil
}

// lvmraid(7), RAID levels and SubLVs: plain raid0 has no rmeta.
// Budget one PE per rmeta for this model. lvcreate(8) striped has none.
func lvmGeometry(p Profile, width uint64) (data, meta uint64, err error) {
	switch p {
	case LVMStriped, LVMRAID0:
		return width, 0, nil
	case LVMRAID1:
		return 1, 1, nil
	case LVMRAID4, LVMRAID5:
		if width >= 3 {
			return width - 1, 1, nil
		}
	case LVMRAID6:
		if width >= 5 {
			return width - 2, 1, nil
		}
	case LVMRAID10:
		if width >= 4 && width%2 == 0 {
			return width / 2, 1, nil
		}
	default:
		return 0, 0, ErrUnsupported
	}
	return 0, 0, ErrInvalid
}
