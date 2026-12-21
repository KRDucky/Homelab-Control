// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux && !sparc64

package walk

// The helper runs as root, so it links the standard library only (ADR 0006),
// and package syscall does not export these. They are the generic Linux uapi
// values, the same on every architecture Go supports; sparc64 (not a Go port)
// uses another O_PATH, so this file does not build there rather than guess.
const (
	oPath       = 0x200000 // O_PATH
	atEmptyPath = 0x1000   // AT_EMPTY_PATH
)
