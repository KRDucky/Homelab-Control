// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

// Package nutinfo interprets supplied NUT telemetry and recommends actions.
// It never polls hardware, reads a clock or executes a recommendation.
package nutinfo

import (
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	MaxBytes   = 64 << 10
	MaxRecords = 256
	MaxLine    = 1024
	MaxFlags   = 64
)

var (
	ErrLimit   = errors.New("NUT input exceeds limits")
	ErrInvalid = errors.New("invalid NUT input metadata")
)

type Link string

const (
	Connected Link = "connected"
	Lost      Link = "lost"
	Unknown   Link = "unknown"
)

// Sample metadata comes from the caller. At is the last observation time,
// not the timestamp of a subsequent failed polling attempt.
type Sample struct {
	ID            string
	At            time.Time
	Communication Link
}

type Reading struct {
	Value     float64
	Available bool
}

type Measurements struct {
	ChargePercent, RuntimeSeconds, BatteryVolts                               Reading
	InputVolts, OutputVolts, InputHz, OutputHz                                Reading
	LoadPercent, Watts, VoltAmps, NominalWatts, NominalVoltAmps, TemperatureC Reading
}

type Finding struct {
	Severity, Code, Resource, Evidence, Response string
	Inferred                                     bool
}

type Snapshot struct {
	Sample
	Manufacturer, Model, Serial, Driver, DriverVersion, DriverState, SelfTest string
	Measurements
	Flags, UnknownFlags []string
	Issues              []Finding
}

func (s Snapshot) Has(flag string) bool { return slices.Contains(s.Flags, flag) }

func validID(s string) bool {
	if len(s) == 0 || len(s) > 128 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("._:@/-", c)) {
			return false
		}
	}
	return true
}

func (s *Snapshot) problem(code, key string) {
	s.Issues = append(s.Issues, Finding{"warning", code, s.ID, key, "Check the driver and obtain a clean reading.", false})
}

func (s *Snapshot) status(value string) error {
	for _, flag := range strings.Fields(value) {
		if s.Has(flag) {
			continue
		}
		if len(s.Flags) >= MaxFlags || len(flag) > 64 {
			return ErrLimit
		}
		s.Flags = append(s.Flags, flag)
		switch flag {
		case "OL", "OB", "LB", "HB", "RB", "CHRG", "DISCHRG", "BYPASS", "CAL", "OFF", "OVER", "TRIM", "BOOST", "FSD":
		default:
			s.UnknownFlags = append(s.UnknownFlags, flag)
		}
	}
	return nil
}

func number(raw string, low, high float64) Reading {
	if raw == "" || len(raw) > 48 {
		return Reading{}
	}
	for _, r := range raw {
		if !strings.ContainsRune("0123456789.+-", r) {
			return Reading{}
		}
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < low || v > high {
		return Reading{}
	}
	return Reading{v, true}
}

type variable struct{ key, value string }

// Parse accepts colon-delimited upsc output. Structural limits fail the
// entire input. Invalid individual readings stay unavailable.
func Parse(meta Sample, text string) (Snapshot, error) {
	if len(text) > MaxBytes {
		return Snapshot{}, ErrLimit
	}
	records := make([]variable, 0, 32)
	for line := range strings.SplitSeq(text, "\n") {
		if len(line) > MaxLine || len(records) >= MaxRecords && strings.TrimSpace(line) != "" {
			return Snapshot{}, ErrLimit
		}
		if strings.TrimSpace(line) == "" {
			continue
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			k = ""
		}
		records = append(records, variable{strings.TrimSpace(k), strings.TrimSpace(v)})
	}
	return parse(meta, records)
}

// ParseVariables accepts a caller-supplied variable map in deterministic order.
func ParseVariables(meta Sample, vars map[string]string) (Snapshot, error) {
	if len(vars) > MaxRecords {
		return Snapshot{}, ErrLimit
	}
	size := 0
	records := make([]variable, 0, len(vars))
	for k, v := range vars {
		if len(k) > MaxLine || len(v) > MaxLine || len(k)+len(v)+2 > MaxLine {
			return Snapshot{}, ErrLimit
		}
		size += len(k) + len(v) + 2
		if size > MaxBytes {
			return Snapshot{}, ErrLimit
		}
		records = append(records, variable{k, strings.TrimSpace(v)})
	}
	slices.SortFunc(records, func(a, b variable) int { return strings.Compare(a.key, b.key) })
	return parse(meta, records)
}

func invalidControl(c rune) bool { return unicode.IsControl(c) && c != '\t' }

func parse(meta Sample, records []variable) (Snapshot, error) {
	if !validID(meta.ID) {
		return Snapshot{}, ErrInvalid
	}
	switch meta.Communication {
	case "":
		meta.Communication = Unknown
	case Connected, Lost, Unknown:
	default:
		return Snapshot{}, ErrInvalid
	}
	s := Snapshot{Sample: meta}
	values := make(map[string]string, len(records))
	for _, r := range records {
		if !validID(r.key) {
			s.problem("malformed-record", "input")
			continue
		}
		if !utf8.ValidString(r.value) || strings.IndexFunc(r.value, invalidControl) >= 0 {
			s.problem("malformed-record", "input")
			if r.key != "ups.status" {
				continue
			}
			// Preserve intact status tokens without joining fragments across corrupt bytes.
			r.value = strings.Map(func(c rune) rune {
				if invalidControl(c) || c == utf8.RuneError {
					return ' '
				}
				return c
			}, r.value)
		}
		if previous, ok := values[r.key]; ok {
			s.problem("duplicate-variable", "input")
			if previous != r.value {
				values[r.key] = ""
			}
		} else {
			values[r.key] = r.value
		}
		// Union duplicate status lines so a later line cannot mask FSD or LB.
		if r.key == "ups.status" {
			if err := s.status(r.value); err != nil {
				return Snapshot{}, err
			}
		}
	}
	identity := func(name string) string {
		if v := values["device."+name]; v != "" {
			return v
		}
		return values["ups."+name]
	}
	s.Manufacturer = identity("mfr")
	s.Model = identity("model")
	s.Serial = identity("serial")
	s.Driver = values["driver.name"]
	s.DriverVersion = values["driver.version"]
	s.DriverState = values["driver.state"]
	s.SelfTest = values["ups.test.result"]
	read := func(key string, low, high float64) Reading {
		raw, ok := values[key]
		if !ok {
			return Reading{}
		}
		v := number(raw, low, high)
		if !v.Available {
			s.problem("invalid-measurement", key)
		}
		return v
	}
	s.ChargePercent = read("battery.charge", 0, 100)
	s.RuntimeSeconds = read("battery.runtime", 0, float64(math.MaxInt64/int64(time.Second)))
	s.BatteryVolts = read("battery.voltage", 0, math.MaxFloat64)
	s.InputVolts = read("input.voltage", 0, math.MaxFloat64)
	s.OutputVolts = read("output.voltage", 0, math.MaxFloat64)
	s.InputHz = read("input.frequency", 0, math.MaxFloat64)
	s.OutputHz = read("output.frequency", 0, math.MaxFloat64)
	s.LoadPercent = read("ups.load", 0, math.MaxFloat64)
	s.Watts = read("ups.realpower", 0, math.MaxFloat64)
	s.VoltAmps = read("ups.power", 0, math.MaxFloat64)
	s.NominalWatts = read("ups.realpower.nominal", 0, math.MaxFloat64)
	s.NominalVoltAmps = read("ups.power.nominal", 0, math.MaxFloat64)
	s.TemperatureC = read("ups.temperature", -273.15, math.MaxFloat64)
	return s, nil
}
