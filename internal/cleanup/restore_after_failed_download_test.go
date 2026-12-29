package cleanup

import (
	"context"
	"database/sql"
	"errors"
	"testing"
)

func TestRestoreAfterANewDownloadFailed(t *testing.T) {
	const now = "2026-01-01T00:00:00Z"
	for _, tc := range []struct {
		name, kind, status string
		knownSlot          bool
		otherSlot          bool
		wantErr            error
	}{
		{"movie, download failed", "slot", "missing", true, true, nil},
		{"episode, download failed", "episode", "missing", true, false, nil},
		{"movie, download running", "slot", "grabbed", true, false, ErrRestoreInUse},
		{"episode, download running", "episode", "grabbed", true, false, ErrRestoreInUse},
		{"older entry, only version", "slot", "missing", false, false, nil},
		{"older entry, version unclear", "slot", "missing", false, true, ErrRestoreInUse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dbm, svc, media := openRecycleBinService(t)
			ctx := context.Background()
			var titleID, rowID int64
			table, mediaType, rel := "slots", "movie", "Movies/Sample (2020)/Sample (2020).mkv"
			if tc.kind == "episode" {
				table, mediaType, rel = "episodes", "tv", "TV/Sample/Season 01/Sample.S01E01.mkv"
			}
			if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
				if err := tx.QueryRow("INSERT INTO titles (media_type, title, year, tmdb_id, created_at, updated_at) VALUES (?, 'Sample', 2020, 7, ?, ?) RETURNING id", mediaType, now, now).Scan(&titleID); err != nil {
					return err
				}
				if tc.otherSlot {
					if _, err := tx.Exec("INSERT INTO slots (title_id, label, profile, status, created_at, updated_at) VALUES (?, '4K', '2160p', 'missing', ?, ?)", titleID, now, now); err != nil {
						return err
					}
				}
				if tc.kind == "episode" {
					return tx.QueryRow("INSERT INTO episodes (title_id, season_number, episode_number, status, created_at, updated_at) VALUES (?, 1, 1, ?, ?, ?) RETURNING id", titleID, tc.status, now, now).Scan(&rowID)
				}
				return tx.QueryRow("INSERT INTO slots (title_id, label, profile, status, created_at, updated_at) VALUES (?, '1080p', '1080p', ?, ?, ?) RETURNING id", titleID, tc.status, now, now).Scan(&rowID)
			}); err != nil {
				t.Fatal(err)
			}
			itemID := rowID
			if !tc.knownSlot {
				itemID = 0
			}
			id := binFile(t, svc, media, rel, tc.kind, itemID, titleID)
			if _, err := svc.RestoreTrashItem(ctx, id); !errors.Is(err, tc.wantErr) {
				t.Fatalf("restore = %v, want %v", err, tc.wantErr)
			}
			var status, path string
			if err := dbm.ReadMain().QueryRow("SELECT status, file_path FROM "+table+" WHERE id = ?", rowID).Scan(&status, &path); err != nil {
				t.Fatal(err)
			}
			wantStatus, wantPath := "available", rel
			if tc.wantErr != nil {
				wantStatus, wantPath = tc.status, ""
			}
			if status != wantStatus || path != wantPath {
				t.Fatalf("library row = %q %q, want %q %q", status, path, wantStatus, wantPath)
			}
		})
	}
}
