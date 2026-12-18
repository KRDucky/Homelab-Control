// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

// Package dockerinstall holds the pure parts of M12-2a, installing Docker
// Engine and Compose from Docker's apt repository with the distribution's
// packages as the fallback (owner 2026-12-18, ADR 0017 item 9, first source
// enrolled under ADR 0015). Nothing here reads the host or runs a program:
// the broker and hc-apt-apply pass file content in.
//
// Trust is decided offline: the key ships in the package and is checked
// against the pinned fingerprint and file digest before anything is written;
// no network answer decides which key APT trusts.
package dockerinstall

import (
	"bytes"
	"crypto/sha1" //nolint:gosec // OpenPGP v4 fingerprints are SHA-1 by definition (RFC 4880 12.2).
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// Pinned values, verified 2026-12-18 (docs/m12/APP-STORE-AND-COMPOSE-MANAGER.md,
// "Installing Docker"): the key download.docker.com serves for Debian and
// Ubuntu, the same file for both.
const (
	// PinnedFingerprint is "Docker Release (CE deb) <docker@docker.com>".
	PinnedFingerprint = "9DC858229FC7DD38854AE2D88D81803C0EBFCD88"
	// SigningSubkey is the only subkey of that key (signing).
	SigningSubkey = "D3306A018370199E527AE7997EA0A9C3F273FCD8"
	// PinnedKeySHA256 is the SHA-256 of the shipped armored key file.
	PinnedKeySHA256 = "1500c1f56fa9e26b9b8f42452a553675796ade0807cdce11975eb98170b3a570"
)

// Fixed paths.
const (
	// ShippedKeyPath is where the package installs Docker's key.
	ShippedKeyPath = "/usr/share/homelab-control/keys/docker.asc"
	// KeyringPath is the keyring docker.sources names in Signed-By.
	KeyringPath = "/etc/apt/keyrings/docker.asc"
	// SourcesPath is the one deb822 source file HomeControl writes.
	SourcesPath = "/etc/apt/sources.list.d/docker.sources"
	// ListPath is the one-line source file Docker's older instructions used.
	ListPath = "/etc/apt/sources.list.d/docker.list"
	// MaxKeyBytes bounds every key file read.
	MaxKeyBytes = 64 << 10
)

// Key is one OpenPGP primary public key with its subkeys (v4 fingerprints,
// upper-case hex).
type Key struct {
	Fingerprint string   `json:"fingerprint"`
	Subkeys     []string `json:"subkeys,omitempty"`
}

// ErrKey is returned for key data that cannot be parsed safely.
var ErrKey = errors.New("not a usable OpenPGP public key")

const (
	armorBegin = "-----BEGIN PGP PUBLIC KEY BLOCK-----"
	armorEnd   = "-----END PGP PUBLIC KEY BLOCK-----"
)

// ParseKeys reads an armored or binary OpenPGP public keyring and returns its
// primary keys. Only v4 key packets are accepted; anything else (a secret
// key, a v5/v6 key, a partial-length packet, trailing garbage) is an error,
// so an unexpected file is never counted as a match.
func ParseKeys(b []byte) ([]Key, error) {
	if len(b) == 0 || len(b) > MaxKeyBytes {
		return nil, ErrKey
	}
	raw := b
	if bytes.Contains(b, []byte(armorBegin)) {
		var err error
		if raw, err = dearmor(string(b)); err != nil {
			return nil, err
		}
	} else if b[0]&0x80 == 0 {
		return nil, ErrKey
	}
	var keys []Key
	for len(raw) > 0 {
		tag, body, rest, err := packet(raw)
		if err != nil {
			return nil, err
		}
		raw = rest
		switch tag {
		case 6, 14:
			fp, err := v4Fingerprint(body)
			if err != nil {
				return nil, err
			}
			if tag == 6 {
				keys = append(keys, Key{Fingerprint: fp})
			} else {
				if len(keys) == 0 {
					return nil, ErrKey
				}
				keys[len(keys)-1].Subkeys = append(keys[len(keys)-1].Subkeys, fp)
			}
		case 2, 12, 13, 17: // signature, trust, user ID, user attribute
		default:
			return nil, ErrKey
		}
	}
	if len(keys) == 0 {
		return nil, ErrKey
	}
	return keys, nil
}

// dearmor decodes exactly one armored public key block and checks its CRC-24.
func dearmor(s string) ([]byte, error) {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	i := strings.Index(s, armorBegin)
	j := strings.Index(s, armorEnd)
	if i < 0 || j < i || strings.Count(s, armorBegin) != 1 || strings.TrimSpace(s[:i]) != "" || strings.TrimSpace(s[j+len(armorEnd):]) != "" {
		return nil, ErrKey
	}
	lines := strings.Split(s[i+len(armorBegin):j], "\n")
	// Armor headers end at the first empty line.
	k := 1
	for ; k < len(lines) && strings.TrimSpace(lines[k]) != ""; k++ {
		if !strings.Contains(lines[k], ": ") {
			k = 0 // no headers: the body starts right after BEGIN
			break
		}
	}
	var body, crc strings.Builder
	for _, ln := range lines[k:] {
		ln = strings.TrimSpace(ln)
		switch {
		case ln == "":
		case strings.HasPrefix(ln, "="):
			crc.WriteString(ln[1:])
		default:
			if crc.Len() > 0 {
				return nil, ErrKey
			}
			body.WriteString(ln)
		}
	}
	raw, err := base64.StdEncoding.DecodeString(body.String())
	if err != nil || len(raw) == 0 {
		return nil, ErrKey
	}
	if crc.Len() > 0 {
		want, err := base64.StdEncoding.DecodeString(crc.String())
		if err != nil || len(want) != 3 {
			return nil, ErrKey
		}
		got := crc24(raw)
		if want[0] != byte(got>>16) || want[1] != byte(got>>8) || want[2] != byte(got) {
			return nil, ErrKey
		}
	}
	return raw, nil
}

// crc24 is the armor checksum of RFC 4880 6.1.
func crc24(b []byte) uint32 {
	crc := uint32(0xB704CE)
	for _, c := range b {
		crc ^= uint32(c) << 16
		for i := 0; i < 8; i++ {
			crc <<= 1
			if crc&0x1000000 != 0 {
				crc ^= 0x1864CFB
			}
		}
	}
	return crc & 0xFFFFFF
}

// packet splits one OpenPGP packet (RFC 4880 4.2) off b.
func packet(b []byte) (tag int, body, rest []byte, err error) {
	if len(b) < 2 || b[0]&0x80 == 0 {
		return 0, nil, nil, ErrKey
	}
	var n, hdr int
	if b[0]&0x40 != 0 { // new format
		tag = int(b[0] & 0x3f)
		switch o := int(b[1]); {
		case o < 192:
			n, hdr = o, 2
		case o < 224:
			if len(b) < 3 {
				return 0, nil, nil, ErrKey
			}
			n, hdr = (o-192)<<8+int(b[2])+192, 3
		case o == 255:
			if len(b) < 6 {
				return 0, nil, nil, ErrKey
			}
			n, hdr = int(binary.BigEndian.Uint32(b[2:6])), 6
		default: // partial body lengths are not used by key packets
			return 0, nil, nil, ErrKey
		}
	} else {
		tag = int(b[0]>>2) & 0x0f
		switch b[0] & 3 {
		case 0:
			n, hdr = int(b[1]), 2
		case 1:
			if len(b) < 3 {
				return 0, nil, nil, ErrKey
			}
			n, hdr = int(binary.BigEndian.Uint16(b[1:3])), 3
		case 2:
			if len(b) < 5 {
				return 0, nil, nil, ErrKey
			}
			n, hdr = int(binary.BigEndian.Uint32(b[1:5])), 5
		default:
			return 0, nil, nil, ErrKey
		}
	}
	if n < 0 || n > len(b)-hdr {
		return 0, nil, nil, ErrKey
	}
	return tag, b[hdr : hdr+n], b[hdr+n:], nil
}

// v4Fingerprint is SHA-1 over 0x99, the two-octet body length and the body.
func v4Fingerprint(body []byte) (string, error) {
	if len(body) < 6 || body[0] != 4 || len(body) > 0xffff {
		return "", ErrKey
	}
	h := sha1.New() //nolint:gosec // see import
	h.Write([]byte{0x99, byte(len(body) >> 8), byte(len(body))})
	h.Write(body)
	return strings.ToUpper(hex.EncodeToString(h.Sum(nil))), nil
}

// FileSHA256 is the hex SHA-256 of b.
func FileSHA256(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// CheckShippedKey verifies the key file the package installed: the exact
// pinned bytes, one primary key with the pinned fingerprint and the pinned
// signing subkey. It runs before any write (broker plan and apply, and again
// in hc-apt-apply).
func CheckShippedKey(b []byte) error {
	if FileSHA256(b) != PinnedKeySHA256 {
		return fmt.Errorf("the shipped Docker key file does not have the pinned SHA-256 %s", PinnedKeySHA256)
	}
	keys, err := ParseKeys(b)
	if err != nil {
		return fmt.Errorf("the shipped Docker key file cannot be parsed: %w", err)
	}
	if !KeyMatches(keys) {
		return fmt.Errorf("the shipped Docker key file is not the pinned key %s", PinnedFingerprint)
	}
	return nil
}

// KeyMatches reports whether a keyring holds exactly Docker's pinned key and
// no other: one primary key with the pinned fingerprint whose subkeys are all
// the pinned signing subkey. A keyring with a second key is not a match,
// because Signed-By trusts every key in the file.
func KeyMatches(keys []Key) bool {
	if len(keys) != 1 || keys[0].Fingerprint != PinnedFingerprint {
		return false
	}
	for _, s := range keys[0].Subkeys {
		if s != SigningSubkey {
			return false
		}
	}
	return true
}

// FormatFingerprint groups a fingerprint in fours, as gpg prints it.
func FormatFingerprint(fp string) string {
	var b strings.Builder
	for i := 0; i < len(fp); i += 4 {
		if i > 0 {
			b.WriteByte(' ')
		}
		end := min(i+4, len(fp))
		b.WriteString(fp[i:end])
	}
	return b.String()
}
