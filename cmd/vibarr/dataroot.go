package main

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

const dataBesideConfigKey = "data_beside_config"

// dataFolderBesideConfig decides whether the default media and staging folders sit next to the
// config folder instead of in the home folder. Only a new install started with a chosen config
// folder switches, and the choice is stored so it never changes under an install in use.
func dataFolderBesideConfig(ctx context.Context, dbm *db.Manager, configDirChosen, containerRoot bool) (bool, error) {
	var raw string
	err := dbm.Main.QueryRowContext(ctx,
		"SELECT value_json FROM settings WHERE namespace = 'system' AND key = ?", dataBesideConfigKey).Scan(&raw)
	if err == nil {
		return raw == "true", nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if !configDirChosen || containerRoot {
		return false, nil
	}
	var users int
	if err := dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM users").Scan(&users); err != nil {
		return false, err
	}
	if users > 0 {
		return false, nil
	}
	err = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			"INSERT OR IGNORE INTO settings (namespace, key, value_json, updated_at) VALUES ('system', ?, 'true', ?)",
			dataBesideConfigKey, time.Now().UTC().Format(time.RFC3339))
		return err
	})
	return err == nil, err
}
