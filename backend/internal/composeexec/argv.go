// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package composeexec

import (
	"path/filepath"
	"slices"
	"strings"

	"homelab-control/backend/internal/composeinfo"
	"homelab-control/backend/internal/dockerinfo"
)

// The closed docker compose grammar (ADR 0017 item 1, ADR 0008 Amendment 23).
// Every argv the helper runs is
//
//	docker compose --ansi never --project-name <p> --project-directory <dir>
//	       -f <dir>/<file> [-f …] [--env-file <dir>/<file>] <verb…>
//
// with <verb…> one of the templates below, and nothing from the request
// except the validated project name, the service of recreate and the files
// the helper itself resolved inside the project directory.
var verbTemplates = map[string][]string{
	composeinfo.ActionUp:          {"up", "--detach", "--no-build"},
	composeinfo.ActionDown:        {"down"},
	composeinfo.ActionRestart:     {"restart"},
	composeinfo.ActionStop:        {"stop"},
	composeinfo.ActionStart:       {"start"},
	composeinfo.ActionPull:        {"pull"},
	composeinfo.ActionRecreate:    {"up", "--detach", "--no-build", "--no-deps", "--force-recreate"},
	composeinfo.ActionDownVolumes: {"down", "--volumes"},
	verbValidate:                  {"config", "--quiet"},
	verbServices:                  {"config", "--services"},
	verbModel:                     {"config", "--no-interpolate", "--format", "json"},
}

// Read-only verbs the helper runs for reviews.
const (
	verbValidate = "validate"
	verbServices = "services"
	verbModel    = "model"
)

// baseArgv is the fixed prefix for one project.
func baseArgv(project, dir string, files []string, envFile string) []string {
	a := []string{"docker", "compose", "--ansi", "never", "--project-name", project, "--project-directory", dir}
	for _, f := range files {
		a = append(a, "-f", dir+"/"+f)
	}
	if envFile != "" {
		a = append(a, "--env-file", dir+"/"+envFile)
	}
	return a
}

// composeArgv builds one command; service is used by recreate only.
func composeArgv(project, dir string, files []string, envFile, verb, service string) []string {
	a := append(baseArgv(project, dir, files, envFile), verbTemplates[verb]...)
	if verb == composeinfo.ActionRecreate {
		a = append(a, service)
	}
	return a
}

// ValidArgv reports whether argv is inside the closed grammar. The runner
// refuses anything else, so a bug in a caller cannot widen what is run.
func ValidArgv(argv []string) bool {
	if len(argv) < 11 || argv[0] != "docker" || argv[1] != "compose" || argv[2] != "--ansi" || argv[3] != "never" ||
		argv[4] != "--project-name" || !composeinfo.ValidProject(argv[5]) || argv[6] != "--project-directory" {
		return false
	}
	dir := argv[7]
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || dir == "/" || strings.ContainsAny(dir, "\x00\n") {
		return false
	}
	inside := func(p string) bool {
		return dockerinfo.Within(p, dir) && p != dir && composeinfo.ValidRelFile(strings.TrimPrefix(p, dir+"/"))
	}
	i, files := 8, 0
	for i+1 < len(argv) && argv[i] == "-f" {
		if !inside(argv[i+1]) {
			return false
		}
		i += 2
		files++
	}
	if files == 0 || files > composeinfo.MaxFiles {
		return false
	}
	if i+1 < len(argv) && argv[i] == "--env-file" {
		if !inside(argv[i+1]) {
			return false
		}
		i += 2
	}
	tail := argv[i:]
	for verb, tpl := range verbTemplates {
		if verb == composeinfo.ActionRecreate {
			if len(tail) == len(tpl)+1 && slices.Equal(tail[:len(tpl)], tpl) && composeinfo.ValidService(tail[len(tpl)]) {
				return true
			}
			continue
		}
		if slices.Equal(tail, tpl) {
			return true
		}
	}
	return false
}
