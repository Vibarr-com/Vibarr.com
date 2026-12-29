package updatecheck

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestAutomaticCheckStaysOffWhenTheSettingCannotBeRead(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	ctx := context.Background()
	enabled := EnabledFromDB(dbm)
	store := func(value string) {
		t.Helper()
		if _, err := dbm.Main.ExecContext(ctx, `INSERT INTO settings (namespace, key, value_json, updated_at)
			VALUES ('general', ?, ?, '2026-12-28T00:00:00Z')
			ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json`,
			CheckForUpdatesSettings, value); err != nil {
			t.Fatal(err)
		}
	}

	if !enabled(ctx) {
		t.Error("no stored choice: want the default, on")
	}
	for value, want := range map[string]bool{"true": true, "false": false, `"off"`: false, "": false} {
		store(value)
		if got := enabled(ctx); got != want {
			t.Errorf("stored %q: enabled = %v, want %v", value, got, want)
		}
	}

	store("false")
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	if enabled(stopped) {
		t.Error("the setting could not be read, yet the check was allowed")
	}
}
