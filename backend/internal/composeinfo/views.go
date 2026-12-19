// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package composeinfo

import "time"

// Views the broker returns to hc-api (and hc-api to the UI).

// SourceView is the editor's read: compose files and masked .env.
type SourceView struct {
	Project *Project `json:"project,omitempty"`
	Source  *Source  `json:"source,omitempty"`
	Refused string   `json:"refused,omitempty"`
}

// RevealView is one .env value, returned only after a step-up.
type RevealView struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// PlanView is a reviewed lifecycle, destroy, adopt or edit plan. Token is
// empty when the plan is refused; Refused says why.
type PlanView struct {
	Project        *Project   `json:"project,omitempty"`
	Review         *Review    `json:"review,omitempty"`
	Refused        string     `json:"refused,omitempty"`
	Conflict       bool       `json:"conflict,omitempty"`
	Risk           string     `json:"risk"`
	StepUpRequired bool       `json:"step_up_required"`
	Token          string     `json:"token,omitempty"`
	ExpiresAt      *time.Time `json:"expires_at,omitempty"`
}

// ApplyView is what an apply did, as observed.
type ApplyView struct {
	OperationID string   `json:"operation_id"`
	Outcome     string   `json:"outcome"` // succeeded, failed, uncertain
	Message     string   `json:"message"`
	Run         *Run     `json:"run,omitempty"`
	Recovery    []string `json:"recovery,omitempty"`
}
