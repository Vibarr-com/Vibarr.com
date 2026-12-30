package cleanup

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func openRecycleBinService(t *testing.T) (*db.Manager, *Service, string) {
	t.Helper()
	media := t.TempDir()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	raw, _ := json.Marshal(media)
	if err := dbm.WriteMain(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'media_dir', ?, '2026-01-01T00:00:00Z')", string(raw))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return dbm, NewService(dbm), media
}

func binFile(t *testing.T, svc *Service, media, rel, kind string, itemID, titleID int64) int64 {
	t.Helper()
	abs := filepath.Join(media, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	it := RunItem{Kind: kind, ItemID: itemID, TitleID: titleID, TitleName: "Sample", RelPath: rel}
	id, err := svc.moveToTrashFor(context.Background(), media, "", abs, nil, it, 1, 5, "cleanup")
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestRestoreWorksAfterTheTitleLeftTheLibrary(t *testing.T) {
	for _, tc := range []struct{ kind, rel string }{
		{"slot", "Movies/Sample (2020)/Sample (2020).mkv"},
		{"episode", "TV/Sample/Season 01/Sample.S01E01.mkv"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			_, svc, media := openRecycleBinService(t)
			// Neither the title nor its slot or episode row exists any more.
			id := binFile(t, svc, media, tc.rel, tc.kind, 41, 40)
			if _, err := svc.RestoreTrashItem(context.Background(), id); err != nil {
				t.Fatalf("restore after the title was removed: %v", err)
			}
			if _, err := os.Stat(filepath.Join(media, filepath.FromSlash(tc.rel))); err != nil {
				t.Fatalf("the file is not back at its original path: %v", err)
			}
		})
	}
}

func TestRestoreStillRefusedWhenTheSlotHasAnotherFile(t *testing.T) {
	dbm, svc, media := openRecycleBinService(t)
	ctx := context.Background()
	const now = "2026-01-01T00:00:00Z"
	var titleID, slotID int64
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRow("INSERT INTO titles (media_type, title, year, tmdb_id, created_at, updated_at) VALUES ('movie', 'Sample', 2020, 7, ?, ?) RETURNING id", now, now).Scan(&titleID); err != nil {
			return err
		}
		return tx.QueryRow("INSERT INTO slots (title_id, label, profile, status, file_path, created_at, updated_at) VALUES (?, '1080p', '1080p', 'available', 'Movies/new.mkv', ?, ?) RETURNING id", titleID, now, now).Scan(&slotID)
	}); err != nil {
		t.Fatal(err)
	}
	for i, itemID := range []int64{slotID, 0} {
		id := binFile(t, svc, media, []string{"Movies/a.mkv", "Movies/b.mkv"}[i], "slot", itemID, titleID)
		if _, err := svc.RestoreTrashItem(ctx, id); !errors.Is(err, ErrRestoreInUse) {
			t.Fatalf("restore over a slot in use (slot id %d) = %v, want ErrRestoreInUse", itemID, err)
		}
	}
}
