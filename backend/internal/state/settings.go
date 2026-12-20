// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// MaxSettingBytes bounds one stored setting value.
const MaxSettingBytes = 64 << 10

// SettingsStore is the key/value settings table (schema version 1). Values
// are JSON documents owned by one feature each, for example the M12-2 Docker
// presets under "docker.presets".
type SettingsStore struct{ db *DB }

// Settings returns the settings store.
func (d *DB) Settings() *SettingsStore { return &SettingsStore{db: d} }

// Get returns the value of key; ok is false when it was never set.
func (s *SettingsStore) Get(ctx context.Context, key string) ([]byte, bool, error) {
	var v string
	err := s.db.sql.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return []byte(v), true, nil
}

// Put stores a JSON value for key, replacing any previous value.
func (s *SettingsStore) Put(ctx context.Context, key string, value []byte) error {
	if key == "" || len(key) > 64 || len(value) == 0 || len(value) > MaxSettingBytes || !json.Valid(value) {
		return fmt.Errorf("invalid setting")
	}
	_, err := s.db.sql.ExecContext(ctx, `INSERT INTO settings(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, string(value))
	return err
}
