// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package composeenv

import (
	"io"
	"maps"
	"path"
	"slices"
	"strings"

	"go.yaml.in/yaml/v4"

	"homelab-control/backend/internal/composeinfo"
)

type service struct {
	profiles []string
	files    []input
	env      Values
}
type input struct {
	file          string
	optional, raw bool
}

func field(n *yaml.Node, k string) *yaml.Node {
	if n != nil && n.Kind == yaml.MappingNode {
		for i := 0; i < len(n.Content); i += 2 {
			if n.Content[i].Value == k {
				return n.Content[i+1]
			}
		}
	}
	return nil
}
func list(n *yaml.Node) []*yaml.Node {
	if n == nil {
		return nil
	}
	if n.Kind == yaml.SequenceNode {
		return n.Content
	}
	return []*yaml.Node{n}
}

// Materialize a bounded, independent tree before interpolation so aliases
// cannot expand values twice or amplify a small file without limit.
func (a *analysis) materialize(n *yaml.Node, depth int) *yaml.Node {
	if depth > 48 || a.nodes >= 32768 || n == nil {
		a.limit()
		return nil
	}
	a.nodes++
	a.materialized += len(n.Value)
	if a.materialized > MaxTotal {
		a.limit()
		return nil
	}
	if n.Kind == yaml.AliasNode {
		return a.materialize(n.Alias, depth+1)
	}
	copyNode := *n
	copyNode.Content = nil
	for _, c := range n.Content {
		child := a.materialize(c, depth+1)
		if child == nil {
			return nil
		}
		copyNode.Content = append(copyNode.Content, child)
	}
	return &copyNode
}

func (a *analysis) mergeKeys(n *yaml.Node, file string, seen map[string]bool) bool {
	var fields []*yaml.Node
	for j := 0; j < len(n.Content); j += 2 {
		k, v := n.Content[j], n.Content[j+1]
		if k.Tag != "!!merge" {
			fields = append(fields, k, v)
			continue
		}
		for _, base := range list(v) {
			if base.Kind != yaml.MappingNode {
				a.issue("error", "invalid-merge", file, "", k.Line)
				return false
			}
			for i := 0; i < len(base.Content); i += 2 {
				key := base.Content[i]
				if !seen[key.Value] {
					fields = append(fields, key, base.Content[i+1])
					seen[key.Value] = true
				}
			}
		}
	}
	n.Content = fields
	return true
}

// Visit scalar values before merging files. Keys never undergo substitution.
func (a *analysis) walk(n *yaml.Node, vars Values, file string, depth int, hidden map[*yaml.Node]bool) bool {
	if a.stopped {
		return false
	}
	if n.Style&yaml.TaggedStyle != 0 {
		a.issue("error", "unsupported-tag", file, "", n.Line)
		return false
	}
	switch n.Kind {
	case yaml.MappingNode:
		seen := map[string]bool{}
		for j := 0; j < len(n.Content); j += 2 {
			k := n.Content[j]
			if k.Kind != yaml.ScalarNode || seen[k.Value] || len(k.Value) > 1024 {
				a.issue("error", "duplicate-or-unsupported-key", file, "", k.Line)
				return false
			}
			seen[k.Value] = true
			if !a.walk(n.Content[j+1], vars, file, depth+1, hidden) {
				return false
			}
		}
		if seen["<<"] && !a.mergeKeys(n, file, seen) {
			return false
		}
	case yaml.SequenceNode:
		for _, v := range n.Content {
			if !a.walk(v, vars, file, depth+1, hidden) {
				return false
			}
		}
	case yaml.ScalarNode:
		if n.Tag == "!!str" && strings.Contains(n.Value, "$") {
			original := n.Value
			n.Value, hidden[n] = a.expand(n.Value, vars, file, n.Line, 0, true)
			if hidden[n] {
				key, _, set := strings.Cut(original, "=")
				if !set || strings.Contains(key, "$") {
					a.unsafeKey[n] = true
				}
			}
		}
	default:
		a.issue("error", "unsupported-alias", file, "", n.Line)
		return false
	}
	return !a.stopped
}

func (a *analysis) relative(dir string, n *yaml.Node, hidden map[*yaml.Node]bool, file string) string {
	if n == nil || n.Kind != yaml.ScalarNode || n.Tag != "!!str" || hidden[n] || len(n.Value) > 1024 || !safe(strings.TrimPrefix(n.Value, "./")) {
		a.issue("error", "external-or-unsafe-path", file, "", 0)
		return ""
	}
	return path.Join(dir, n.Value)
}

func (a *analysis) include(n *yaml.Node, vars Values, file string, depth int, hidden map[*yaml.Node]bool) {
	for _, item := range list(n) {
		if a.stopped {
			return
		}
		target := item
		if item.Kind == yaml.MappingNode {
			target = field(item, "path")
			if field(item, "project_directory") != nil || len(item.Content) > 4 || len(item.Content) == 4 && field(item, "env_file") == nil {
				a.issue("error", "unsupported-include", file, "", item.Line)
				continue
			}
		}
		p := a.relative(path.Dir(file), target, hidden, file)
		if p == "" {
			continue
		}
		if a.stack[p] {
			a.issue("error", "include-cycle", file, "", item.Line)
			continue
		}
		scope := Values{}
		if env := field(item, "env_file"); env != nil {
			for _, ref := range list(env) {
				if name := a.relative(path.Dir(file), ref, hidden, file); name != "" {
					a.load(name, false, false, false, scope, vars)
				}
			}
		} else {
			name := path.Join(path.Dir(p), ".env")
			if _, ok := a.files[name]; ok && path.Dir(p) != path.Dir(file) {
				a.load(name, false, false, false, scope, vars)
			}
		}
		maps.Copy(scope, vars)
		a.project([]string{p}, scope, depth+1)
	}
}

func (a *analysis) merge(s *service, n *yaml.Node, file, dir string, hidden map[*yaml.Node]bool, vars Values) {
	bad := func(node *yaml.Node) { a.issue("error", "unsupported-service-input", file, "", node.Line) }
	if n.Kind != yaml.MappingNode || field(n, "extends") != nil {
		bad(n)
		return
	}
	for _, profile := range list(field(n, "profiles")) {
		if profile.Kind != yaml.ScalarNode || profile.Value == "" {
			bad(profile)
			continue
		}
		s.profiles = append(s.profiles, profile.Value)
	}
	for _, item := range list(field(n, "env_file")) {
		ref := item
		var in input
		if item.Kind == yaml.MappingNode {
			ref = field(item, "path")
			for j := 0; j < len(item.Content); j += 2 {
				v := item.Content[j+1]
				switch item.Content[j].Value {
				case "path":
				case "required":
					if v.Kind != yaml.ScalarNode || v.Value != "true" && v.Value != "false" {
						bad(v)
					}
					in.optional = v.Value == "false"
				case "format":
					if v.Value != "raw" {
						bad(v)
					}
					in.raw = true
				default:
					bad(v)
				}
			}
		}
		in.file = a.relative(dir, ref, hidden, file)
		if in.file != "" {
			s.files = append(s.files, in)
		}
	}
	env := field(n, "environment")
	if env == nil {
		return
	}
	seen := map[string]bool{}
	add := func(k, text string, set bool, v *yaml.Node) {
		if !composeinfo.ValidEnvKey(k) || v.Kind != yaml.ScalarNode {
			bad(v)
			return
		}
		if seen[k] {
			a.issue("warning", "duplicate", file, k, v.Line)
		}
		seen[k] = true
		value := Value{text, file, v.Line, set, hidden[v] || a.sensitive(k)}
		if !set {
			a.used[k] = true
			if supplied, ok := vars[k]; ok {
				value = supplied
			} else {
				value.Text = ""
				a.issue("info", "unset", file, k, v.Line)
			}
		}
		s.env[k] = value
	}
	switch env.Kind {
	case yaml.MappingNode:
		for j := 0; j < len(env.Content); j += 2 {
			v := env.Content[j+1]
			add(env.Content[j].Value, v.Value, v.Tag != "!!null", v)
		}
	case yaml.SequenceNode:
		for _, v := range env.Content {
			k, text, set := strings.Cut(v.Value, "=")
			if a.unsafeKey[v] {
				bad(v)
				continue
			}
			add(k, text, set, v)
		}
	default:
		bad(env)
	}
}

func (a *analysis) project(files []string, vars Values, depth int) {
	if depth > MaxDepth || a.stopped {
		a.limit()
		return
	}
	services := map[string]*service{}
	dir := path.Dir(files[0])
	for _, file := range files {
		if a.stopped {
			return
		}
		text, ok := a.read(file, false)
		if !ok {
			continue
		}
		var doc, extra yaml.Node
		dec := yaml.NewDecoder(strings.NewReader(text))
		if dec.Decode(&doc) != nil || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode || dec.Decode(&extra) != io.EOF {
			a.issue("error", "invalid-compose", file, "", 0)
			continue
		}
		root := a.materialize(doc.Content[0], 0)
		if root == nil {
			return
		}
		hidden := map[*yaml.Node]bool{}
		if !a.walk(root, vars, file, 0, hidden) {
			continue
		}
		a.stack[file] = true
		a.include(field(root, "include"), vars, file, depth, hidden)
		delete(a.stack, file)
		group := field(root, "services")
		if group == nil {
			continue
		}
		if group.Kind != yaml.MappingNode {
			a.issue("error", "invalid-services", file, "", group.Line)
			continue
		}
		for j := 0; j < len(group.Content); j += 2 {
			name := group.Content[j].Value
			if !composeinfo.ValidService(name) {
				a.issue("error", "invalid-service", file, "", group.Content[j].Line)
				continue
			}
			if services[name] == nil {
				services[name] = &service{env: Values{}}
			}
			a.merge(services[name], group.Content[j+1], file, dir, hidden, vars)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(services)) {
		if a.stopped {
			return
		}
		s := services[name]
		if len(s.profiles) > 0 && !slices.Contains(a.opts.Profiles, "*") && !slices.ContainsFunc(s.profiles, func(p string) bool { return slices.Contains(a.opts.Profiles, p) }) {
			continue
		}
		if _, ok := a.Services[name]; ok {
			a.issue("error", "include-conflict", files[0], "", 0)
			continue
		}
		runtime := Values{}
		if len(s.files) > 0 {
			lookup := Values{}
			for k, v := range s.env {
				if v.Set {
					lookup[k] = v
				}
			}
			maps.Copy(lookup, vars)
			for _, in := range s.files {
				a.load(in.file, in.optional, in.raw, true, runtime, lookup)
			}
		}
		image := a.supplied(a.opts.Images[name], "image")
		maps.Copy(image, runtime)
		maps.Copy(image, s.env)
		a.Services[name] = image
	}
}
