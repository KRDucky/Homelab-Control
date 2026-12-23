// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package storagecap

import "strings"

// Disk identity spelling (HC-016). The inventory (storageinfo), the storage
// write operations, the bay layout and replacement plans all name a disk by
// the same canonical persist identity:
//
//	wwn       "naa.<hex>" or "eui.<hex>", lowercase
//	nvme-uuid "uuid.<uuid>", lowercase
//	serial    the vendor string, unchanged (case-sensitive)
//
// This is the key, not what a person reads: the UI shows the serial printed
// on the drive label (owner decision 2026-12-21).

// Designator validates a kernel wwid-style designator ("naa.", "eui." or
// "uuid." followed by hex, any case) and returns its identity kind and
// canonical spelling. Only a well-formed, non-zero NAA (types 2, 5 or 6) or
// EUI designator is a world-wide name; NAA type 3 is locally assigned, and an
// all-zero value is a placeholder shared by unrelated devices.
func Designator(raw string) (IdentityKind, string, bool) {
	lower := strings.ToLower(strings.TrimSpace(raw))
	prefix, rest, _ := strings.Cut(lower, ".")
	switch prefix {
	case "naa":
		if validNAA(rest) {
			return IdentityWWN, lower, true
		}
	case "eui":
		if validEUI(rest) {
			return IdentityWWN, lower, true
		}
	case "uuid":
		if validUUID(rest) {
			return IdentityNVMeUUID, lower, true
		}
	}
	return "", "", false
}

// CanonicalIdentity returns the canonical spelling of a persist identity.
// A WWN may also be written as "0x<hex>" or bare hex, as udev's by-id names
// do; euiHint says the disk names it as an EUI (an nvme-eui by-id path), else
// a value that is a valid NAA is read as NAA and any other as EUI. An NVMe
// UUID may be written without its "uuid." prefix.
func CanonicalIdentity(kind IdentityKind, value string, euiHint bool) (string, bool) {
	switch kind {
	case IdentityWWN:
		v := strings.ToLower(strings.TrimSpace(value))
		if strings.HasPrefix(v, "naa.") || strings.HasPrefix(v, "eui.") {
			_, c, ok := Designator(v)
			return c, ok
		}
		v = strings.TrimPrefix(v, "0x")
		switch {
		case !euiHint && validNAA(v):
			return "naa." + v, true
		case validEUI(v):
			return "eui." + v, true
		}
	case IdentityNVMeUUID:
		v := strings.ToLower(strings.TrimSpace(value))
		if !strings.HasPrefix(v, "uuid.") {
			v = "uuid." + v
		}
		if k, c, ok := Designator(v); ok && k == IdentityNVMeUUID {
			return c, true
		}
	case IdentitySerial:
		if value != "" && strings.TrimSpace(value) == value {
			return value, true
		}
	}
	return "", false
}

// WWNHex is the hex digits of a canonical WWN, as udev spells them in by-id
// names (wwn-0x<hex>, nvme-eui.<hex>).
func WWNHex(canonical string) string {
	_, h, _ := strings.Cut(canonical, ".")
	return h
}

// IdentityKey is the comparison key of a persist identity: two spellings of
// one disk get one key. A WWN compares by its digits, so "naa." and "eui."
// readings of the same value are one disk (the conservative choice for
// overlap and lock checks). A value that does not validate keeps its raw
// spelling and so never equals a valid identity.
func IdentityKey(kind IdentityKind, value string) string {
	if c, ok := CanonicalIdentity(kind, value, false); ok {
		if kind == IdentityWWN {
			c = WWNHex(c)
		}
		return string(kind) + ":" + c
	}
	return string(kind) + ":" + value
}

// validNAA checks the NAA field (first nibble) against the designator length:
// 8 bytes for types 2 (IEEE extended) and 5 (IEEE registered), 16 bytes for
// type 6 (IEEE registered extended). Type 3 (locally assigned) is refused.
func validNAA(h string) bool {
	if !lowerHex(h) || allZero(h) {
		return false
	}
	switch len(h) {
	case 16:
		return h[0] == '2' || h[0] == '5'
	case 32:
		return h[0] == '6'
	}
	return false
}

// validEUI accepts EUI-64 (8 bytes), the 12-byte SCSI form and NVMe NGUID
// (16 bytes).
func validEUI(h string) bool {
	return lowerHex(h) && (len(h) == 16 || len(h) == 24 || len(h) == 32) && !allZero(h)
}

func validUUID(u string) bool {
	if len(u) != 36 || u[8] != '-' || u[13] != '-' || u[18] != '-' || u[23] != '-' {
		return false
	}
	h := u[:8] + u[9:13] + u[14:18] + u[19:23] + u[24:]
	return len(h) == 32 && lowerHex(h) && !allZero(h)
}

func lowerHex(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func allZero(s string) bool { return strings.Trim(s, "0") == "" }
