// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package nutinfo

import (
	"fmt"
	"math"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

var epoch = time.Unix(1700000000, 0)
var policy = Policy{Timeout: time.Minute, Stabilize: 30 * time.Second, ConserveAfter: 10 * time.Second, PrepareAfter: 5 * time.Minute, PrepareCharge: 20, PrepareRuntime: 3 * time.Minute, ShutdownBudget: time.Minute}

func sample(t testing.TB, status string, offset time.Duration) Snapshot {
	t.Helper()
	s, err := Parse(Sample{"ups-a", epoch.Add(offset), Connected}, "ups.status: "+status)
	if err != nil {
		t.Fatal(err)
	}
	return s
}
func has(d Decision, code string) bool {
	return slices.ContainsFunc(d.Findings, func(f Finding) bool { return f.Code == code })
}
func TestSynthetic(t *testing.T) {
	b, err := os.ReadFile("testdata/synthetic.upsc")
	if err != nil {
		t.Fatal(err)
	}
	s, err := Parse(Sample{"ups-a", epoch, Connected}, string(b))
	if err != nil || s.Manufacturer != "Synthetic Power" || s.Model != "Fixture 1500" || s.Serial != "TEST-001" || s.Driver != "dummy-ups" || s.DriverVersion != "2.8.1" || s.SelfTest != "Done and passed" {
		t.Fatal(s, err)
	}
	for _, tc := range []struct {
		got  Reading
		want float64
	}{
		{s.ChargePercent, 94.5}, {s.RuntimeSeconds, 1810}, {s.BatteryVolts, 27.3}, {s.InputVolts, 229.1}, {s.OutputVolts, 230}, {s.InputHz, 50}, {s.OutputHz, 49.9}, {s.LoadPercent, 40}, {s.Watts, 360}, {s.VoltAmps, 600}, {s.NominalWatts, 900}, {s.NominalVoltAmps, 1500}, {s.TemperatureC, 28.2},
	} {
		if !tc.got.Available || tc.got.Value != tc.want {
			t.Error(tc)
		}
	}
	d := Evaluate(s, epoch, policy, History{}, nil)
	if !d.State.Charging || !d.State.Fresh || !d.State.RuntimeAvailable || !slices.Equal(d.Actions, []Action{Continue}) || len(d.Findings) > 0 {
		t.Fatal(d)
	}
}

func TestStatus(t *testing.T) {
	for _, tc := range []struct {
		flags  string
		action Action
		code   string
	}{
		{"OL", Continue, "runtime-missing"}, {"OL HB TRIM", Continue, "runtime-missing"},
		{"OB DISCHRG", Notify, "utility-failure"}, {"OB LB DISCHRG", Critical, "low-battery"},
		{"OL FSD", Critical, "nut-critical"}, {"LB", Notify, "low-battery"}, {"OL RB", Notify, "replace-battery"},
		{"OL OVER", Notify, "overload"}, {"OFF", Notify, "offline"}, {"OL UNKNOWN", Notify, "unknown-status"},
		{"OB OL", Notify, "conflicting-status"}, {"OL CHRG DISCHRG", Notify, "conflicting-status"},
		{"OL BOOST TRIM", Notify, "conflicting-status"}, {"OL BYPASS CAL", Notify, "limited-protection"},
		{"", Notify, "unknown-status"}, {"OL LB HB", Notify, "conflicting-status"},
	} {
		t.Run(tc.flags, func(t *testing.T) {
			s := sample(t, tc.flags, 0)
			d := Evaluate(s, epoch, policy, History{}, nil)
			if d.Actions[0] != tc.action || !has(d, tc.code) {
				t.Fatal(d)
			}
			if strings.Contains(tc.flags, "UNKNOWN") && !slices.Equal(s.UnknownFlags, []string{"UNKNOWN"}) {
				t.Fatal(s)
			}
			for _, f := range d.Findings {
				if f.Severity == "" || f.Evidence == "" || f.Response == "" || f.Resource != s.ID {
					t.Fatal(f)
				}
			}
		})
	}
}

func TestMeasurements(t *testing.T) {
	for _, bad := range []string{"", "NaN", "Inf", "-1", "1e300", "5.0s", "1_000", "999999999999999999999999999"} {
		s, err := ParseVariables(Sample{ID: "x"}, map[string]string{"battery.runtime": bad, "battery.charge": "101", "ups.load": "115", "ups.temperature": "-5"})
		if err != nil || s.RuntimeSeconds.Available || s.ChargePercent.Available || s.LoadPercent.Value != 115 || s.TemperatureC.Value != -5 || len(s.Issues) != 2 {
			t.Fatal(bad, s, err)
		}
	}
	s := sample(t, "FSD\nups.status: OL\nbattery.runtime: 20\nbattery.runtime: 500\nbad line", 0)
	if s.RuntimeSeconds.Available || len(s.Issues) < 3 || Evaluate(s, epoch, policy, History{}, nil).Actions[0] != Critical {
		t.Fatal(s)
	}
}

func TestThresholds(t *testing.T) {
	for _, tc := range []struct {
		extra  string
		outage time.Duration
		action Action
		want   bool
	}{
		{"battery.charge: 20", 0, Prepare, true}, {"battery.charge: 20.1", 0, Prepare, false},
		{"battery.runtime: 180", 0, Prepare, true}, {"battery.runtime: 181", 0, Prepare, false},
		{"battery.runtime: 60", 0, Critical, true}, {"battery.runtime: 61", 0, Critical, false},
		{"battery.runtime: 0", 0, Critical, true}, {"", 9 * time.Second, Conserve, false},
		{"", 10 * time.Second, Conserve, true}, {"", 5 * time.Minute, Prepare, true},
	} {
		s := sample(t, "OB\n"+tc.extra, 0)
		d := Evaluate(s, epoch, policy, History{Outage: tc.outage}, nil)
		if slices.Contains(d.Actions, tc.action) != tc.want {
			t.Fatal(tc, d)
		}
		if tc.action == Critical && tc.want && !has(d, "insufficient-runtime") {
			t.Fatal(d)
		}
	}
}

func TestRecovery(t *testing.T) {
	var history History
	for _, tc := range []struct {
		sec    int
		flags  string
		action Action
	}{
		{0, "OB", Notify}, {10, "OB", Notify}, {15, "OL", DeferMaintenance}, {42, "OL", DeferMaintenance},
		{43, "OB", Notify}, {44, "OL", DeferMaintenance}, {73, "OL", DeferMaintenance}, {74, "OL", Recover}, {75, "OL", Continue},
	} {
		s := sample(t, tc.flags, time.Duration(tc.sec)*time.Second)
		d := Evaluate(s, s.At, policy, history, nil)
		if d.Actions[0] != tc.action {
			t.Fatal(tc, d)
		}
		history = d.Next
	}
}

func TestCommunication(t *testing.T) {
	for _, tc := range []struct {
		status   string
		link     Link
		age      time.Duration
		critical bool
	}{
		{"OL", Lost, 0, false}, {"OL", Unknown, 0, false}, {"OL", Connected, time.Minute, false},
		{"OB", Connected, time.Minute, true}, {"FSD", Lost, time.Hour, true},
	} {
		s := sample(t, tc.status, 0)
		s.Communication = tc.link
		d := Evaluate(s, s.At.Add(tc.age), policy, History{}, nil)
		code := "communication-loss"
		if tc.link == Unknown {
			code = "communication-unknown"
		}
		if !has(d, code) || tc.age >= time.Minute && !has(d, "stale") || slices.Contains(d.Actions, Critical) != tc.critical || slices.Contains(d.Actions, Continue) {
			t.Fatal(tc, d)
		}
	}
	prev := sample(t, "OB", 0)
	missing := sample(t, "", 30*time.Second)
	missing.Communication = Lost
	d := Evaluate(missing, missing.At, policy, History{Previous: &prev}, nil)
	missing.At = epoch.Add(time.Minute)
	d = Evaluate(missing, missing.At, policy, d.Next, nil)
	if d.Actions[0] != Critical || !has(d, "battery-timeout") || d.State.CriticalSignal {
		t.Fatal(d)
	}
}

func TestPriorities(t *testing.T) {
	work := []Workload{{"db", "database", true, 0}, {"a", "container", true, 2}, {"b", "container", true, 1}, {"pool", "mdadm-rebuild", true, 1}, {"gateway", "container", false, 0}}
	for _, k := range []string{"zfs-resilver", "zfs-scrub", "snapraid-sync", "btrfs-balance", "backup", "vm", "share"} {
		work = append(work, Workload{k, k, false, 0})
	}
	s := sample(t, "OB", 0)
	h := History{Outage: time.Minute}
	d := Evaluate(s, epoch, policy, h, work)
	if !slices.Equal(d.Selected, []string{"b", "a"}) || !slices.Contains(d.Actions, StopSelected) || !reflect.DeepEqual(d, Evaluate(s, epoch, policy, h, work)) {
		t.Fatal(d)
	}
	for _, flags := range []string{"OL FSD", "OB LB", "OB LB OL OVER"} {
		for _, p := range []Policy{policy, {}, {Timeout: time.Minute, PrepareCharge: math.NaN()}} {
			d = Evaluate(sample(t, flags, 0), epoch, p, h, work)
			if !slices.Equal(d.Actions, []Action{Critical, Notify, DeferMaintenance}) || len(d.Selected) != 0 || !has(d, "shutdown-consideration") {
				t.Fatal(d)
			}
		}
	}
}
func TestFleet(t *testing.T) {
	a, b := sample(t, "FSD", 0), sample(t, "OL", 0)
	b.ID = "ups-b"
	devs := []Device{{Current: a, Policy: policy}, {Current: b, Policy: policy}}
	feeds := []Feed{{"host", "ups-a", "primary", "pair"}, {"host", "ups-b", "standalone", "pair"}, {"remote", "ups-a", "secondary", ""}}
	f, err := EvaluateFleet(epoch, devs, feeds)
	if err != nil || f.Devices["ups-a"].Actions[0] != Critical || f.Devices["ups-b"].Actions[0] != Continue || len(f.Feeds) != 3 {
		t.Fatal(f, err)
	}
	devs[1].Current.Communication = Lost
	f, err = EvaluateFleet(epoch, devs, nil)
	if err != nil || !has(f.Devices["ups-b"], "communication-loss") || f.Devices["ups-a"].Actions[0] != Critical || len(f.Feeds) > 0 {
		t.Fatal(f, err)
	}
	if _, err = EvaluateFleet(epoch, devs, append(feeds, feeds[0])); err != ErrInvalid {
		t.Fatal(err)
	}
}
func TestLimits(t *testing.T) {
	for _, input := range []string{strings.Repeat("x", MaxBytes+1), strings.Repeat("a: b\n", MaxRecords+1), strings.Repeat("X", MaxLine+1), "ups.status: " + strings.Repeat("A", 65)} {
		if _, err := Parse(Sample{ID: "a"}, input); err != ErrLimit {
			t.Fatal(err)
		}
	}
	if _, err := EvaluateFleet(epoch, make([]Device, 33), nil); err != ErrLimit {
		t.Fatal(err)
	}
	d := Evaluate(sample(t, "FSD", 0), epoch, policy, History{}, make([]Workload, MaxWorkloads+1))
	if d.Actions[0] != Critical || !has(d, "workload-limit") {
		t.Fatal(d)
	}
}

func ExampleEvaluate() {
	at := time.Unix(1700000000, 0)
	s, err := Parse(Sample{"rack", at, Connected}, "ups.status: OB LB\nbattery.runtime: 48")
	if err != nil {
		return
	}
	result := Evaluate(s, at, Policy{Timeout: time.Minute}, History{}, nil)
	fmt.Println(result.State.Utility, result.Actions[0])
	// Output: on-battery request-critical-handling
}

func BenchmarkParse(b *testing.B) {
	raw, err := os.ReadFile("testdata/synthetic.upsc")
	if err != nil {
		b.Fatal(err)
	}
	text := string(raw)
	b.ReportAllocs()
	for b.Loop() {
		Parse(Sample{"ups-a", epoch, Connected}, text)
	}
}
func BenchmarkEvaluate(b *testing.B) {
	s := sample(b, "OB DISCHRG\nbattery.runtime: 310", 0)
	w := []Workload{{"app", "container", true, 1}, {"pool", "zfs-resilver", false, 0}}
	b.ReportAllocs()
	for b.Loop() {
		Evaluate(s, epoch, policy, History{Outage: time.Minute}, w)
	}
}

func TestNoFalseRecoveryOrEscalation(t *testing.T) {
	battery := sample(t, "OB", 0)
	restored := sample(t, "OL", time.Second)
	// A stale newer observation of utility must not be labelled stale battery.
	d := Evaluate(restored, restored.At.Add(time.Minute), policy, History{Previous: &battery}, nil)
	if has(d, "battery-timeout") || slices.Contains(d.Actions, Recover) {
		t.Fatal(d)
	}
	later := sample(t, "OL", 2*time.Minute)
	d = Evaluate(later, later.At, policy, d.Next, nil)
	if slices.Contains(d.Actions, Recover) || d.Next.Stable != 0 {
		t.Fatal(d)
	}
	for _, flags := range []string{"OB CAL", "OB BYPASS", "OB VENDOR", "OB OL"} {
		d = Evaluate(sample(t, flags, 0), epoch, policy, History{Outage: time.Minute}, []Workload{{"app", "container", true, 1}})
		if len(d.Selected) != 0 {
			t.Fatal(d)
		}
	}
}
func TestBoundedMetadata(t *testing.T) {
	for _, m := range []Sample{{ID: "bad\nname"}, {ID: "a", Communication: "invalid"}} {
		if _, err := Parse(m, ""); err != ErrInvalid {
			t.Fatal(err)
		}
	}
	vars := map[string]string{}
	for i := range MaxRecords + 1 {
		vars[fmt.Sprint(i)] = "value"
	}
	if _, err := ParseVariables(Sample{ID: "a"}, vars); err != ErrLimit {
		t.Fatal(err)
	}
	s := sample(t, "OB", 0)
	d := Evaluate(s, epoch, policy, History{Outage: time.Minute}, []Workload{{"app", "container", true, 1}, {"app", "database", false, 0}})
	if len(d.Selected) != 0 || !has(d, "ambiguous-workload") {
		t.Fatal(d)
	}
}

func TestCorruptStatusRetainsCriticalTokens(t *testing.T) {
	for _, flags := range []string{"FSD\x07", "OB\x00LB", "OL \xff FSD", "OB LB \x07 OTHER"} {
		s := sample(t, flags, 0)
		d := Evaluate(s, epoch, policy, History{}, nil)
		if !has(d, "malformed-record") || d.Actions[0] != Critical {
			t.Fatal(d)
		}
	}
	if sample(t, "F\x00SD", 0).Has("FSD") {
		t.Fatal("joined corrupted token")
	}
}
func TestIdenticalMeasurementRetainsValue(t *testing.T) {
	s := sample(t, "OB\nbattery.charge: 10\nbattery.charge: 10\nbattery.runtime: 30\nbattery.runtime: 30", 0)
	d := Evaluate(s, epoch, policy, History{}, nil)
	if !s.ChargePercent.Available || s.ChargePercent.Value != 10 || !has(d, "duplicate-variable") || d.Actions[0] != Critical {
		t.Fatal(d)
	}
}
func TestInvalidFleetReturnsNoPartialDecisions(t *testing.T) {
	devices := []Device{{Current: sample(t, "OL", 0), Policy: policy}}
	for _, f := range []Feed{{"host", "missing", "primary", ""}, {"host", "ups-a", "wrong", ""}, {"", "ups-a", "secondary", ""}} {
		got, err := EvaluateFleet(epoch, devices, []Feed{f})
		if err != ErrInvalid || got.Devices != nil || got.Feeds != nil {
			t.Fatal(got, err)
		}
	}
}
