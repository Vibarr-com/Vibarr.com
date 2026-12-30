package cleanup

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

// seedShow creates a show with one 16-byte file per path and a service that uses mediaDir.
func seedShow(t *testing.T, rels []string) (dbm *db.Manager, svc *Service, mediaDir string, titleID int64) {
	t.Helper()
	dir := t.TempDir()
	mediaDir = t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	const created = "2026-12-01T00:00:00Z"
	raw, _ := json.Marshal(mediaDir)
	if err := dbm.WriteMain(context.Background(), func(tx *sql.Tx) error {
		if _, err := tx.Exec("INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'media_dir', ?, ?)", string(raw), created); err != nil {
			return err
		}
		if err := tx.QueryRow("INSERT INTO titles (media_type, tmdb_id, title, year, created_at, updated_at) VALUES ('tv', 8101, 'Show', 2024, ?, ?) RETURNING id", created, created).Scan(&titleID); err != nil {
			return err
		}
		for i, rel := range rels {
			if _, err := tx.Exec("INSERT INTO episodes (title_id, season_number, episode_number, status, file_path, file_size_bytes, created_at, updated_at) VALUES (?, 1, ?, 'available', ?, 16, ?, ?)", titleID, i+1, rel, created, created); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, rel := range rels {
		full := filepath.Join(mediaDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("0123456789abcdef"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dbm, NewService(dbm), mediaDir, titleID
}

func showPaths(n int) []string {
	rels := make([]string, n)
	for i := range rels {
		rels[i] = fmt.Sprintf("TV/Show/Show - S01E%02d.mkv", i+1)
	}
	return rels
}

func TestSlowRollbackPutsEveryFileBackAndNeverLeavesAKeptTitleToAutoPurge(t *testing.T) {
	old := rollbackStepTimeout
	rollbackStepTimeout = 2 * time.Second
	defer func() { rollbackStepTimeout = old }()

	rels := showPaths(6)
	dbm, svc, mediaDir, tid := seedShow(t, rels)
	abs := func(i int) string { return filepath.Join(mediaDir, filepath.FromSlash(rels[i])) }

	// Once the fifth file has moved, the sixth disappears, so its move fails. Putting files back is then
	// slow, and the first file's place has been taken, so that one has to stay in the recycle bin.
	broken := false
	svc.SetClock(func() time.Time {
		if !broken {
			if _, err := os.Lstat(abs(4)); os.IsNotExist(err) {
				broken = true
				_ = os.Remove(abs(5))
				_ = os.WriteFile(abs(0), []byte("newer"), 0o644)
			}
		} else {
			time.Sleep(350 * time.Millisecond)
		}
		return time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	})

	res, err := svc.TrashTitleFiles(context.Background(), tid, "tv")
	if err == nil {
		t.Fatal("want the failed move reported")
	}
	var purgeable int
	if err := dbm.ReadMain().QueryRow("SELECT COUNT(*) FROM library_trash WHERE reason = ? AND restored_at = '' AND purged_at = ''", reasonTitleDeleted).Scan(&purgeable); err != nil {
		t.Fatal(err)
	}
	if purgeable != 0 {
		t.Fatalf("%d files of a kept title would be purged automatically", purgeable)
	}
	for i := 1; i < 5; i++ {
		if _, err := os.Lstat(abs(i)); err != nil {
			t.Errorf("file %d was not put back: %v", i+1, err)
		}
	}
	if res.Moved != 1 || res.Bytes != 16 {
		t.Fatalf("result = %+v, want only the blocked file left in the recycle bin", res)
	}
	var available int
	if err := dbm.ReadMain().QueryRow("SELECT COUNT(*) FROM episodes WHERE title_id = ? AND status = 'available' AND episode_number BETWEEN 2 AND 5", tid).Scan(&available); err != nil {
		t.Fatal(err)
	}
	if available != 4 {
		t.Fatalf("%d episodes available again, want 4", available)
	}
}
