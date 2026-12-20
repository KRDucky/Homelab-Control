// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package state

import (
	"context"
	"path/filepath"
	"testing"
)

func TestSettingsGetPut(t *testing.T) {
	db, err := Open(filepath.Join(dir(t), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	if _, ok, err := db.Settings().Get(ctx, "docker.presets"); ok || err != nil {
		t.Fatalf("unset: %v %v", ok, err)
	}
	if err := db.Settings().Put(ctx, "docker.presets", []byte(`{"version":1}`)); err != nil {
		t.Fatal(err)
	}
	if err := db.Settings().Put(ctx, "docker.presets", []byte(`{"version":2}`)); err != nil {
		t.Fatal(err)
	}
	v, ok, err := db.Settings().Get(ctx, "docker.presets")
	if !ok || err != nil || string(v) != `{"version":2}` {
		t.Fatalf("%s %v %v", v, ok, err)
	}
	if db.Settings().Put(ctx, "x", []byte("not json")) == nil {
		t.Fatal("invalid JSON stored")
	}
}
