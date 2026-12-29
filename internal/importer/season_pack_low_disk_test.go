package importer

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
)

func TestSeasonPackStaysRetryableWhenTheMediaDiskIsFull(t *testing.T) {
	dir := t.TempDir()
	stageDir := filepath.Join(dir, "staging")
	mediaDir := filepath.Join(dir, "media")
	packDir := filepath.Join(stageDir, "Show.S01.1080p.WEB-DL")
	_ = os.MkdirAll(packDir, 0o755)
	_ = os.MkdirAll(mediaDir, 0o755)
	old := time.Now().Add(-time.Hour)
	for _, ep := range []string{"Show.S01E01.1080p.WEB-DL.mkv", "Show.S01E02.1080p.WEB-DL.mkv"} {
		p := filepath.Join(packDir, ep)
		_ = os.WriteFile(p, make([]byte, 4096), 0o644)
		_ = os.Chtimes(p, old, old)
	}

	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	var titleID int64
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, "INSERT INTO titles (media_type, title, year, created_at, updated_at) VALUES ('tv', 'Show', 2022, ?, ?) RETURNING id", now, now).Scan(&titleID); err != nil {
			return err
		}
		for ep := 1; ep <= 2; ep++ {
			if _, err := tx.ExecContext(ctx, "INSERT INTO episodes (title_id, season_number, episode_number, name, status, created_at, updated_at) VALUES (?, 1, ?, '', 'missing', ?, ?)", titleID, ep, now, now); err != nil {
				return err
			}
		}
		return nil
	})
	dl := downloads.NewService(dbm)
	item, _ := dl.CreateDownload(ctx, "Show.S01.1080p.WEB-DL", "usenet")
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, "UPDATE downloads SET title_id = ? WHERE id = ?", titleID, item.ID)
		return e
	})

	// Hardlinks are impossible and the low-disk brake is on, so no episode can be placed.
	prevLink := linkFn
	linkFn = func(string, string) error { return &os.LinkError{Op: "link", Err: syscall.EXDEV} }
	t.Cleanup(func() { linkFn = prevLink })
	imp := New(dbm, dl, nil, Config{
		StagingDir: func(context.Context) string { return stageDir },
		MediaDir:   func(context.Context) string { return mediaDir },
		LowDisk:    func() bool { return true },
	}, Options{StableFor: 0})

	if _, err := imp.ImportOne(ctx, item.ID, packDir); err == nil {
		t.Fatal("the import cannot succeed while the disk is full")
	}
	got, err := dl.GetDownload(ctx, item.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State == "failed" || got.State == "blocked" {
		t.Fatalf("a full disk must leave the season pack retryable, got state %q", got.State)
	}
}
