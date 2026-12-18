// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package dockerinstall

import "time"

// Next steps the status view recommends.
const (
	NextNone          = "none"           // Docker and Compose are installed
	NextSourceDocker  = "source-docker"  // add (or reuse) Docker's source and refresh the package lists
	NextInstallDocker = "install-docker" // install Docker's packages
	NextSwitchDocker  = "switch-docker"  // optional: replace docker.io with Docker's packages
	NextInstallDistro = "install-distro" // install the distribution's packages (fallback)
	NextBlocked       = "blocked"        // a mismatching source, a bad shipped key or an unsupported host
)

// KeyCheck is the result of checking the shipped key.
type KeyCheck struct {
	Path        string `json:"path"`
	Fingerprint string `json:"fingerprint"`
	OK          bool   `json:"ok"`
	Error       string `json:"error,omitempty"`
}

// Status is docker.install.status: what is installed, where it would come
// from, and what the operator can do next. It changes nothing.
type Status struct {
	Distro         Distro       `json:"distro"`
	Supported      bool         `json:"supported"`
	Reason         string       `json:"reason,omitempty"`
	DockerSuite    bool         `json:"docker_suite"`
	SuitesVerified string       `json:"suites_verified"`
	ShippedKey     KeyCheck     `json:"shipped_key"`
	Source         SourceReport `json:"source"`
	Installed      []Installed  `json:"installed"`
	Engine         string       `json:"engine"` // docker-ce | docker.io | none
	Compose        string       `json:"compose"`
	Candidates     []Candidate  `json:"candidates"`
	CandidatesNote string       `json:"candidates_note,omitempty"`
	Helper         string       `json:"apt_helper"` // available | disabled
	Next           string       `json:"next"`
	Alternatives   []string     `json:"alternatives"`
	Notes          []string     `json:"notes,omitempty"`
}

// PlannedFile is one file a source plan writes or reuses.
type PlannedFile struct {
	Path    string `json:"path"`
	Action  string `json:"action"` // create | reuse
	Mode    string `json:"mode"`
	Content string `json:"content,omitempty"`
}

// SourcePlan is docker.install.source.plan.
type SourcePlan struct {
	Source               string        `json:"source"`
	Distro               Distro        `json:"distro"`
	Files                []PlannedFile `json:"files"`
	Fingerprint          string        `json:"fingerprint,omitempty"`
	Refresh              string        `json:"refresh"` // the closed apt-get update command
	Risk                 string        `json:"risk"`
	StepUpRequired       bool          `json:"step_up_required"`
	ConfirmationRequired bool          `json:"confirmation_required"`
	Token                string        `json:"token"`
	ExpiresAt            time.Time     `json:"expires_at"`
	Effect               string        `json:"effect"`
	Consequences         []string      `json:"consequences"`
}

// PackagesPlan is docker.install.packages.plan, built from APT's own
// simulation of the exact install command apply runs.
type PackagesPlan struct {
	Source               string    `json:"source"`
	Distro               Distro    `json:"distro"`
	Targets              []string  `json:"targets"` // name=version, the install argv after "--"
	Changes              []Change  `json:"changes"`
	Removals             []Change  `json:"removals"`
	Command              string    `json:"command"`
	DaemonRestart        bool      `json:"daemon_restart"`
	TypedConfirmation    string    `json:"typed_confirmation,omitempty"`
	Risk                 string    `json:"risk"`
	StepUpRequired       bool      `json:"step_up_required"`
	ConfirmationRequired bool      `json:"confirmation_required"`
	Token                string    `json:"token"`
	ExpiresAt            time.Time `json:"expires_at"`
	Effect               string    `json:"effect"`
	Consequences         []string  `json:"consequences"`
}

// SwitchConfirmation is the text the operator types to remove the
// distribution's Docker packages.
const SwitchConfirmation = "switch to docker-ce"

// Step is one verified step of an apply.
type Step struct {
	Step   string `json:"step"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
}

// Outcome is the result of a source or packages apply.
type Outcome struct {
	OperationID string      `json:"operation_id"`
	Action      string      `json:"action"`
	Outcome     string      `json:"outcome"`
	Message     string      `json:"message"`
	Steps       []Step      `json:"steps"`
	Installed   []Installed `json:"installed,omitempty"`
	DockerState string      `json:"docker_service,omitempty"`
	Log         string      `json:"log,omitempty"` // where APT's output went
}

// LogUnit is the transient unit APT runs in; its output is in the journal.
const LogUnit = "homelab-control-docker-apt.service"
