package vpn_test

import (
	"context"
	"database/sql"
	"testing"
)

func TestMalformedKillSwitchSettingFailsClosed(t *testing.T) {
	ctx := context.Background()
	g, dbm, _ := openTestGuard(t)
	t.Cleanup(g.DrainCallbacks)

	setRaw := func(raw string) {
		t.Helper()
		if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `
				INSERT INTO settings (namespace, key, value_json, updated_at)
				VALUES ('vpn', 'kill_switch_enabled', ?, '2026-01-01T00:00:00Z')
				ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json`,
				raw,
			)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Non-boolean string "true" or corrupted JSON must fail closed (enabled=true).
	for _, raw := range []string{`"true"`, `"yes"`, `not-json`} {
		setRaw(raw)
		cfg := g.GetConfig(ctx)
		if !cfg.KillSwitchEnabled {
			t.Fatalf("raw=%s: expected fail-closed KillSwitchEnabled=true, got false", raw)
		}
	}

	// Explicit false string still parses as false.
	setRaw(`"false"`)
	cfg := g.GetConfig(ctx)
	if cfg.KillSwitchEnabled {
		t.Fatalf(`raw="false": expected KillSwitchEnabled=false, got true`)
	}
}
