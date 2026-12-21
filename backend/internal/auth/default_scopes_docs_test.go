// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package auth

import (
	"os"
	"slices"
	"strings"
	"testing"
)

// A reader deciding whether to omit --scopes must see every default grant.
func TestDocumentedDefaultScopes(t *testing.T) {
	b, err := os.ReadFile("../../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(b), "### Default account scopes\n\n")
	if !ok {
		t.Fatal("missing default scopes list in README")
	}
	list, _, _ := strings.Cut(rest, "\n\n")
	got := strings.Split(strings.Trim(list, "`"), ", ")
	want := strings.Split(DefaultScopes, ",")
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("README default scopes %q, hlctl grants %q", got, want)
	}
}
