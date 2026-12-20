<!-- SPDX-FileCopyrightText: 2026 The Homelab Control Authors -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# Storage capacity estimates

`homelab-control/backend/internal/capacity` is a standalone, standard-library Go package for planning inside the backend module. It has no dependencies on inventory, broker, filesystem access, configuration, network or persistent state. A result never authorizes an operation.

## Contract

- Pass `Calculate` a `Layout` containing one `Group` or several top-level ZFS data vdevs. Profiles are the exported constants below. Group order is preserved. Do not count the same underlying device through multiple layers.
- Give each drive a positive `uint64` byte count and a unique case-sensitive slot ID of 1–128 bytes without surrounding whitespace, slash, NUL, CR or LF. Slot IDs are caller-defined references that stay stable across replacements. The engine cannot verify identity, detect aliases or resolve paths. Only SnapRAID accepts the `Parity` flag.
- The maximum input is 32 groups, 256 drives total and 256 ordered replacement stages. These are workload limits, independent of vendor constraints.
- Success returns `Estimated=true`. For every group and aggregate, raw = usable + redundancy + unavailable. Redundancy counts capacity devoted to copies or parity. Unavailable counts stranded space and byte rounding. A nonempty group or stage `Warning` is nonblocking. `Failures` counts arbitrary simultaneous losses tolerated in the simplified data model. For a ZFS pool this is the minimum across vdevs. Read `Protection` for qualifications.
- Errors block the result. Use `errors.Is` with `ErrInvalid` (bad sizes, IDs, member counts or parity), `ErrUnsupported` (unsupported topology, profile, parity count or shrink), `ErrLimit` or `ErrOverflow`. No partial result is returned. Group and drive indices are zero-based. Stage errors identify the one-based step.
- `Simulate` uses the same inputs plus an ordered list of same-slot replacements. Each stage contains the affected group, the aggregate capacity, the previous slot size and the incremental usable gain. The initial layout and caller slices remain unchanged. Repeated replacements of one slot use its last size. Equal sizes are allowed. A blocking intermediate state invalidates the plan even when a later step would repair it.

## Example

```go
layout := capacity.Layout{{
    Profile: capacity.ZFSMirror,
    Drives: []capacity.Drive{
        {ID: "left", Bytes: 4_000_000_000_000},
        {ID: "right", Bytes: 4_000_000_000_000},
    },
}}
plan, err := capacity.Simulate(layout, []capacity.Replacement{
    {ID: "left", Bytes: 8_000_000_000_000},
    {ID: "right", Bytes: 8_000_000_000_000},
})
if err != nil {
    return err
}
for _, stage := range plan.Stages {
    fmt.Println(stage.Replacement.ID, stage.GainBytes, stage.Group.Replacement)
}
```

After the first swap the smaller leg still limits usable capacity to 4 TB. The second swap makes another 4 TB possible after resilvering and expansion. See the executable `ExampleSimulate` test.

## Model and limitations

Let N be member count, S the smallest member size and R the raw sum. All division rounds down to whole bytes.

| Profile | Minimum | Estimated usable bytes |
|---|---:|---|
| ZFSMirror, MDRAID1 | 2 | S |
| RAIDZ1, RAIDZ2, RAIDZ3 | parity + 1 | (N − parity) × S |
| MDRAID5, MDRAID6 | 3, 4 | (N − parity) × S |
| MDRAID10 | 2 | N × S / 2, two near copies |
| MDRAID0 | 2 | R, Linux variable-width strip zones |
| BtrfsSingle, LVMLinear, MergerFS | 1 | R |
| BtrfsRAID0 | 2 | Smaller of R and twice the sum excluding the largest disk |
| BtrfsRAID1, BtrfsRAID1C3, BtrfsRAID1C4 | 2, 3, 4 | Maximum logical data with the requested number of distinct-device copies |
| SnapRAID | one data and one parity | Sum of data sizes. Each of one to six dedicated parity disks must cover the largest data disk at full utilization. Excess parity space is unavailable. |

For C Btrfs copies, excluding the largest k drives leaves at least C − k copies of every logical byte on the rest. The minimum of remaining capacity divided by C − k for k from 0 through C − 1 gives the ideal placement bound. No sorting is needed. For example, drives of 4, 4 and 8 TB at RAID1 can hold 8 TB. RAID0 assumes stripes can use different subsets of at least two devices.

These are ideal fresh-layout upper bounds. They omit metadata, alignment, minimum chunk and extent sizes, reserved space, filesystems, compression, fragmentation, health, workspace and existing utilization. Real placement may be less efficient. Btrfs metadata can have different protection. MergerFS files must fit one branch. SnapRAID protects a synchronized snapshot and relies on intact content files. Parity budgeting ignores filesystem and parity-file overhead.

`Replacement` and `Expansion` on each group describe conditions and alternatives, not automatic growth. Model each swap only after successful rebuild, verification and explicit resizing where applicable. For a wider array, added vdev or changed topology, supply a separate proposed layout to Calculate. No reshape, evacuation, migration feasibility or transient degraded capacity is simulated. RAIDZ widening depends on feature support and can retain older parity ratios. Spare vdevs, dRAID, other RAID10 geometries, mixed backend stacks, split parity files and LVM thin provisioning are outside this contract. Use CalculateSetup for SSD roles and tiered placement.

Calculation is linear in drives plus groups with bounded identity storage. Simulation takes at most O(drives × stages) time and O(drives + groups + stages) space. It copies each changed group's drive slice at most once. Sums are checked before addition. Fixed-width products and copy costs are bounded by the validated raw sum.

## Verification

From the backend module run `go test -race ./internal/capacity`, `go vet ./internal/capacity` and `go test -run '^$' -bench . -benchmem ./internal/capacity`. Tests use synthetic byte counts only.

Profile references include the [Linux md manual](https://man7.org/linux/man-pages/man4/md.4.html), [Btrfs profiles](https://btrfs.readthedocs.io/en/latest/mkfs.btrfs.html), [OpenZFS expansion notes](https://openzfs.github.io/openzfs-docs/man/master/8/zpool-attach.8.html) and [SnapRAID FAQ](https://www.snapraid.it/faq).

## SSD cache and tiered placement

Use `CalculateSetup(Setup{Data: layout, Cache: cache, Tiers: tiers})` to design a configuration. `Data` is the ordinary storage layout. `Cache` may be nil or one explicit cache layer. `Tiers` may contain multiple dedicated groups. Each slot must be unique across the entire setup. The same 256-drive limit includes cache SSDs. Data and tier groups together may number at most 32. The engine trusts the supplied roles and cannot verify physical media, support, health or failure-domain independence.

| Backend | Dedicated fast data | Cache or journal |
|---|---|---|
| LVM2 Linear | Fast LV on separate, explicitly chosen PVs | DMCache in WriteThrough or WriteBack mode, or DMWritecache in WriteBack mode |
| mdadm | Separate SSD array with its own supported md profile | MDJournal on RAID5/6, or a separate Bcache layer above any modeled md array. Both support WriteThrough and WriteBack in the planner |
| ZFS | Separate fast pool for selected datasets | L2ARC in ReadOnly mode across the backing pool. SLOG and SpecialMetadata are distinct tier roles |

For example, combine slow storage, a dedicated fast LV and a cache for the slow LV.

```go
setup := capacity.Setup{
    Data: capacity.Layout{{Profile: capacity.LVMLinear, Drives: []capacity.Drive{
        {ID: "capacity", Bytes: 8_000_000_000_000},
    }}},
    Cache: &capacity.SSDCache{
        Kind: capacity.DMCache, Mode: capacity.WriteThrough,
        Devices: []capacity.SSD{{ID: "cache", Bytes: 500_000_000_000, ReservedBytes: 8_000_000_000}},
    },
    Tiers: []capacity.Tier{{Role: capacity.FastData, Group: capacity.Group{
        Profile: capacity.LVMLinear,
        Drives: []capacity.Drive{{ID: "fast", Bytes: 2_000_000_000_000}},
    }}},
}
plan, err := capacity.SimulateSetup(setup, []capacity.Replacement{
    {ID: "cache", Bytes: 1_000_000_000_000},
    {ID: "fast", Bytes: 4_000_000_000_000},
})
if err != nil {
    return err
}
fmt.Println(plan.Stages[0].DataGainBytes, plan.Stages[1].DataGainBytes)
// 0 2000000000000
```

Read the placement and replacement requirements on each tier. Fast data is independently addressable. The planner assumes manual placement and migration. It does not move files, set up volumes, change kernel settings or predict automatic promotion based on workload.

### Accounting and safety

The physical total equals DataBytes + CacheBytes + ReservedBytes + LogBytes + SpecialBytes + RedundancyBytes + UnavailableBytes. DataBytes aggregates ordinary usable space and dedicated fast data across separate storage domains. A single file or volume cannot necessarily span them. Redundancy includes replicas of dedicated logs and special devices. SSD reservations are supplied by the caller per cache device. Zero reserves give a theoretical upper bound. Check metadata, alignment, write endurance, power-loss safety and RAM requirements independently.

- L2ARC accepts multiple independent SSDs. Loss discards cached reads. Rewarming can take time.
- SLOG holds synchronous intent records. A standalone or mirrored log is supported. It adds no ordinary capacity. Consider crash recovery, latency and power-loss protection.
- SpecialMetadata holds persistent allocations. Losing a special vdev can lose the whole pool. A single or under-replicated special device triggers a warning and reduces DataFailures. SmallBlockBytes models one dataset policy across all special vdevs. Zero disables optional small-data placement. Nonzero thresholds must be powers of two from 512 bytes through 16 MiB and still require feature and dataset checks. Metadata demand, spillover and actual small-block occupancy depend on the workload. See ExampleCalculateSetup in tiers_test.go for all three ZFS roles together.
- Write-back caches can contain the only durable version of acknowledged writes. DirtyDataAtRisk and Warning flag this independently of DataFailures. The latter describes ordinary and persistent tier data only. The write cache and md journal models use one dedicated SSD. Mirrored write caches, multiple cache layers and split-device layouts are unsupported.

SimulateSetup validates the full configuration after each ordered, nonshrinking replacement and returns per-stage Totals and DataGainBytes. Reservations remain fixed and must be reviewed after resizing. For topology changes compare two complete proposals. The simulator does not check migration feasibility or provide execution instructions. It retains aggregate snapshots only and revalidates at most 256 drives per step.

Further reading includes [OpenZFS device roles](https://openzfs.github.io/openzfs-docs/man/master/7/zpoolconcepts.7.html), [LVM cache types](https://man7.org/linux/man-pages/man7/lvmcache.7.html), [md parity journal](https://docs.kernel.org/driver-api/md/raid5-cache.html) and [bcache](https://docs.kernel.org/admin-guide/bcache.html).
