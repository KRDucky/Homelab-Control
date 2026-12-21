<!-- SPDX-FileCopyrightText: 2026 The Homelab Control Authors -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# NUT status and power advice

This offline Go package has no broker, hardware, service, storage, clock or
network access. It neither starts nor supervises NUT. Keep independent
NUT emergency protection configured and running even when Homelab Control
is absent. No return value authorizes or performs a state change.

## Example

```go
at := time.Unix(1700000000, 0)
sample := nutinfo.Sample{ID: "rack-a", At: at, Communication: nutinfo.Connected}
s, err := nutinfo.Parse(sample, "ups.status: OB LB\nbattery.runtime: 48")
if err != nil {
    return err
}
p := nutinfo.Policy{Timeout: time.Minute, Stabilize: 2 * time.Minute}
d := nutinfo.Evaluate(s, at, p, nutinfo.History{}, nil)
// d.Actions[0] == nutinfo.Critical. Carry d.Next to the next evaluation.
```

The timestamp, identity and measurements above are synthetic. See
`ExampleEvaluate` and `testdata/synthetic.upsc` for runnable coverage.

## Input contract

Parse takes one UPS's colon-separated upsc output. ParseVariables accepts
a string map. Supply a stable logical ID, observation time and communication
state from the collector. The last successful sample time must not advance
on a failed poll. Supply Lost for explicit failure, Connected for success.
An omitted link is Unknown. Neither an OL flag nor an idle driver proves
connectivity. A zero or future timestamp cannot be fresh. Evaluate accepts
an explicit evaluation time. Keep snapshots and their slices immutable.

| NUT inputs | Meaning |
| --- | --- |
| device.mfr, device.model, device.serial | Identity strings with ups.* fallback. The caller ID remains authoritative. |
| driver.name, driver.version, driver.state, ups.test.result | Opaque evidence. reconnect.trying and reconnect.wait indicate communication loss. |
| battery.charge, battery.runtime, battery.voltage | Percent, estimated seconds and volts |
| input.voltage, output.voltage, input.frequency, output.frequency | Volts and hertz |
| ups.load, ups.realpower, ups.power | Percent (can exceed 100), watts and VA |
| ups.realpower.nominal, ups.power.nominal, ups.temperature | Rated watts and VA, temperature in °C |
| ups.status | Whitespace-separated flags. OL and OB describe the reported mode. OFF describes device output. LB, HB, RB, CHRG, DISCHRG describe battery condition. OVER, CAL, BYPASS, TRIM, BOOST and FSD remain independent observations. |

Read a measurement only when Available is true. Missing, malformed or
conflicting numeric values never stand in for a zero measurement. Decimal
numbers only. No unit suffixes, exponents, negative electrical quantities,
charge above 100 or temperatures below absolute zero. Unknown variables
are ignored. Unknown status tokens are retained, and duplicate status lines
are combined to preserve critical evidence. A malformed record generates
a finding without echoing its contents. Corrupt bytes in status values
separate tokens so intact protection flags survive. Identical duplicate
measurements retain their value and generate a warning. Treat identity, self-test and unknown
flag text as untrusted and potentially sensitive. Do not log whole snapshots.

Per device limits are 64 KiB, 256 records, 1,024 bytes per line and 64 unique
flags of at most 64 bytes each. IDs use ASCII letters, digits and ._:@/-
up to 128 bytes. Structural errors return ErrLimit or ErrInvalid. Discard
a failed parse, report loss of visibility, and retain the last good observation.
Use snapshots produced by this package. Inputs are not an external wire API.

## Decisions

- State retains last observed flags, utility mode, link health, freshness,
  runtime availability and uncertainty separately. A finding records severity,
  code, resource, evidence, suggested response and whether the condition is
  inferred. OB alone is evidence of battery operation. Utility loss is inferred
  and suppressed during calibration. Missing runtime is informational.
- FSD or simultaneous OB and LB always puts Critical first, even with
  conflicting flags, stale readings, invalid policy or active storage work.
  LB on its own is not proof of utility loss. Losing contact for Timeout
  after a battery observation also requests critical handling as an inference.
  These rules follow the protection signals in the
  [NUT upsmon configuration reference](https://networkupstools.org/docs/man/upsmon.conf.html).
  They do not implement upsmon's timers, primary/secondary synchronization
  or host-wide supply quorum.
- Timeout is positive. A sample reaches timeout at equality. All other
  durations must be nonnegative. On battery, ConserveAfter and PrepareAfter
  compare elapsed outage duration. PrepareCharge is 0–100 percent.
  PrepareRuntime and ShutdownBudget compare the fresh runtime estimate with
  configured durations. All boundaries are inclusive. Zero duration triggers
  are disabled. Zero charge still calls for preparation and zero runtime on
  battery calls for critical handling. No extrapolation from load or voltage.
- Pass History{} initially. With no Previous, Outage or Stable is the supplied
  elapsed duration at this sample. With Previous, durations are through that
  observation. Feed Next back per UPS in timestamp order. Interrupted utility
  observations or gaps reaching Timeout restart stabilization. Recover is
  permission to consider recovery after Stabilize, never an automatic restart.
  Zero Stabilize permits immediate recovery on healthy evidence.
- Actions can coexist. Critical suppresses optional stop, preparation and
  recovery suggestions. Otherwise review the entire action list. On confirmed
  battery conservation only explicitly Nonessential containers qualify for
  StopSelected, in ascending numeric priority then ID order. Ambiguous IDs,
  calibration, bypass, uncertainty and preparation suppress selection.
- Workloads are active observations only. Kinds are zfs-resilver, zfs-scrub,
  mdadm-rebuild, btrfs-balance, snapraid-sync, backup, container, database,
  vm and share. Unknown kinds are ignored. Never assume pause or cancellation
  is safe. Storage progress cannot postpone critical handling. Over 256
  workloads drops optional selection and adds a warning.
- EvaluateFleet accepts up to 32 unique UPS devices and 256 host/UPS feeds.
  Roles are standalone, primary and secondary. Multiple hosts may share a UPS.
  IndependentGroup records explicitly declared redundant feeds for a host.
  Empty groups imply no redundancy. Decisions remain per device, including
  when one link fails. Invalid topology returns an error and an empty fleet. Do not infer a
  safe host state from the number of devices or from a healthy peer.

## Verification and limits

From backend run `go test -race -cover ./internal/nutinfo`,
`go vet ./internal/nutinfo` and
`go test -run '^$' -bench . -benchmem ./internal/nutinfo`.
Tests use supplied data only. No hardware or installed-system validation
is implied. Vendor-specific units, per-phase readings, self-test interpretation,
collection, scheduling, actual workload coordination and control remain outside
this package.
