package db

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// An older backup may date from before the owner turned sign-in on, so a recovery that runs by
// itself must not open the server again.
func TestBootRecoveryNeverBringsSignInBackSwitchedOff(t *testing.T) {
	for _, tc := range []struct {
		name, saved, want string
		damage            func(t *testing.T, path string)
	}{
		{"no sign-in, damaged file", "no_auth", "login", func(t *testing.T, p string) {
			if err := os.WriteFile(p, []byte("this is not a database"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"home network bypass, missing file", "local_bypass", "login", func(t *testing.T, p string) {
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
		}},
		{"reverse proxy sign-in is kept", "proxy_auth", "proxy_auth", func(t *testing.T, p string) {
			if err := os.WriteFile(p, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			dir := t.TempDir()
			mainPath, actPath, backups := filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"), filepath.Join(dir, "backups")
			dbm, err := Open(mainPath, actPath)
			if err != nil {
				t.Fatal(err)
			}
			if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
				_, err := tx.ExecContext(ctx, `INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'auth_mode', ?, '2026-12-01T00:00:00Z')
					ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json`, `"`+tc.saved+`"`)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if _, _, err := dbm.CreateVerifiedBackup(ctx, backups, "auto"); err != nil {
				t.Fatal(err)
			}
			if err := dbm.Close(); err != nil {
				t.Fatal(err)
			}
			for _, suffix := range []string{"-wal", "-shm"} {
				if err := os.Remove(mainPath + suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
					t.Fatal(err)
				}
			}
			tc.damage(t, mainPath)

			recovered, rep, err := OpenWithRecovery(mainPath, actPath, backups)
			if err != nil {
				t.Fatal(err)
			}
			defer recovered.Close()
			if !rep.MainRecovered {
				t.Fatal("the backup was not used")
			}
			var got string
			if err := recovered.Main.QueryRowContext(ctx, "SELECT value_json FROM settings WHERE namespace = 'general' AND key = 'auth_mode'").Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != `"`+tc.want+`"` {
				t.Errorf("sign-in mode after the recovery = %s, want %q", got, tc.want)
			}
		})
	}
}
