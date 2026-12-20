// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package types

import (
	"time"

	"homelab-control/backend/internal/replaceexec"
	"homelab-control/backend/internal/replaceplan"
)

// ReplaceReview is the plan op's answer. Token is empty when the plan is refused.
type ReplaceReview struct {
	Report         replaceplan.Report `json:"report"`
	Commands       [][]string         `json:"commands"`
	Refused        string             `json:"refused,omitempty"`
	Risk           string             `json:"risk"`
	StepUpRequired bool               `json:"step_up_required"`
	Token          string             `json:"token,omitempty"`
	ExpiresAt      time.Time          `json:"expires_at,omitempty"`
	// ConfirmSerial: the apply needs the new disk's label serial typed in.
	ConfirmSerial bool     `json:"confirm_serial"`
	Consequences  []string `json:"consequences"`
}

// ReplaceOutcome is the apply result.
type ReplaceOutcome struct {
	OperationID string                   `json:"operation_id"`
	Outcome     string                   `json:"outcome"`
	Message     string                   `json:"message"`
	Steps       []replaceexec.StepResult `json:"steps"`
	Recovery    []string                 `json:"recovery,omitempty"`
}
