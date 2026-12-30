package media

import (
	"context"
	"database/sql"
	"testing"
)

func TestReplacedFileKeepsTheNewestWatchPosition(t *testing.T) {
	const older, newer = "2026-12-01T00:00:00Z", "2026-12-02T00:00:00Z"
	for _, tc := range []struct {
		name         string
		oldAt, newAt string
		newRel       string
		want         float64
	}{
		{"position under the old name is newer", newer, older, "Movies/a.mp4", 600},
		{"position under the new name is newer", older, newer, "Movies/a.mp4", 900},
		{"file name does not change", newer, older, "Movies/a.mkv", 600},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dbm := openPresetDB(t)
			ctx := context.Background()
			if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
				for _, q := range []string{
					`INSERT INTO users (id, username, password_hash, role, created_at) VALUES (1, 'one', 'hash', 'owner', '` + older + `'), (2, 'two', 'hash', 'member', '` + older + `')`,
					`INSERT INTO watch_progress (user_id, root_id, rel_path, position_s, duration_s, updated_at) VALUES
						(1, '', 'Movies/a.mkv', 600, 3600, '` + tc.oldAt + `'),
						(1, '', 'Movies/a.mp4', 900, 3600, '` + tc.newAt + `'),
						(2, '', 'Movies/a.mp4', 50, 3600, '` + older + `')`,
				} {
					if _, err := tx.ExecContext(ctx, q); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}

			if err := NewTranscodeStore(dbm).UpdateLibraryPaths(ctx, "Movies/a.mkv", tc.newRel, 1234); err != nil {
				t.Fatalf("UpdateLibraryPaths: %v", err)
			}

			var pos float64
			if err := dbm.Main.QueryRowContext(ctx, `SELECT position_s FROM watch_progress WHERE user_id = 1 AND rel_path = ?`, tc.newRel).Scan(&pos); err != nil {
				t.Fatal(err)
			}
			if pos != tc.want {
				t.Fatalf("position = %v, want %v", pos, tc.want)
			}
			if err := dbm.Main.QueryRowContext(ctx, `SELECT position_s FROM watch_progress WHERE user_id = 2 AND rel_path = 'Movies/a.mp4'`).Scan(&pos); err != nil || pos != 50 {
				t.Fatalf("other viewer's position = %v, err = %v", pos, err)
			}
		})
	}
}
