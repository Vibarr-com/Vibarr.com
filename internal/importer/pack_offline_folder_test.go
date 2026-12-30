package importer

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
)

// A season pack must not be written into an empty TV folder that should hold a tracked episode.
func TestSeasonPackWaitsWhileItsFolderLooksUnmounted(t *testing.T) {
	dir := t.TempDir()
	stageDir := filepath.Join(dir, "staging")
	mediaDir := filepath.Join(dir, "media")
	packDir := filepath.Join(stageDir, "Show.S01.1080p.WEB-DL")
	tvDir := filepath.Join(mediaDir, "TV")
	for _, d := range []string{packDir, tvDir, filepath.Join(mediaDir, "Movies", "Some Movie (2001)")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-time.Hour)
	for _, ep := range []string{"Show.S01E01.1080p.WEB-DL.mkv", "Show.S01E02.1080p.WEB-DL.mkv"} {
		p := filepath.Join(packDir, ep)
		if err := os.WriteFile(p, make([]byte, 4096), 0o644); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(p, old, old)
	}
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	const trackedRel = "TV/Other/Season 01/Other - S01E01.mkv"
	var titleID int64
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, "INSERT INTO titles (media_type, title, year, created_at, updated_at) VALUES ('tv', 'Show', 2022, ?, ?) RETURNING id", now, now).Scan(&titleID); err != nil {
			return err
		}
		for ep := 1; ep <= 2; ep++ {
			if _, err := tx.ExecContext(ctx, "INSERT INTO episodes (title_id, season_number, episode_number, name, status, created_at, updated_at) VALUES (?, 1, ?, '', 'missing', ?, ?)", titleID, ep, now, now); err != nil {
				return err
			}
		}
		var otherID int64
		if err := tx.QueryRowContext(ctx, "INSERT INTO titles (media_type, title, year, created_at, updated_at) VALUES ('tv', 'Other', 2020, ?, ?) RETURNING id", now, now).Scan(&otherID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO episodes (title_id, season_number, episode_number, name, status, file_path, created_at, updated_at) VALUES (?, 1, 1, '', 'available', ?, ?, ?)", otherID, trackedRel, now, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	dl := downloads.NewService(dbm)
	client := builtInUsenet(t, dl, stageDir)
	storeOutcome(t, stageDir, downloads.CompletedDownload{ClientID: client.ID, ClientName: "Built-In", ExternalID: "vibarr_nzb_pack", Name: "Show.S01.1080p.WEB-DL", OutputPath: packDir, SizeBytes: 8192})
	item, err := dl.CreateDownload(ctx, "Show.S01.1080p.WEB-DL", "usenet")
	if err != nil {
		t.Fatal(err)
	}
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, "UPDATE downloads SET title_id = ?, client_id = ?, client_name = 'Built-In', external_id = 'vibarr_nzb_pack' WHERE id = ?", titleID, client.ID, item.ID)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	clock := time.Date(2026, 12, 12, 20, 0, 0, 0, time.UTC)
	imp := New(dbm, dl, nil, Config{
		StagingDir: func(context.Context) string { return stageDir },
		MediaDir:   func(context.Context) string { return mediaDir },
	}, Options{StableFor: 0, Now: func() time.Time { return clock }, MaxSweepRetries: 5, RetryBackoff: []time.Duration{time.Minute}})

	for i := 0; i < 8; i++ {
		rep, err := imp.Sweep(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if rep.Imported != 0 {
			t.Fatalf("sweep %d imported into a folder that looks unmounted: %+v", i+1, rep)
		}
		clock = clock.Add(10 * time.Minute)
	}
	if entries, _ := os.ReadDir(tvDir); len(entries) != 0 {
		t.Fatalf("nothing may be written into the empty mount point, found %d entries", len(entries))
	}
	got, err := dl.GetDownload(ctx, item.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State == "failed" || got.State == "blocked" || got.State == "imported" {
		t.Fatalf("the pack must keep waiting, got state=%q (%s)", got.State, got.LastError)
	}
	for _, ep := range []string{"Show.S01E01.1080p.WEB-DL.mkv", "Show.S01E02.1080p.WEB-DL.mkv"} {
		if _, err := os.Stat(filepath.Join(packDir, ep)); err != nil {
			t.Fatalf("downloaded episode lost while waiting: %v", err)
		}
	}

	back := filepath.Join(mediaDir, filepath.FromSlash(trackedRel))
	if err := os.MkdirAll(filepath.Dir(back), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(back, make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	rep, err := imp.Sweep(ctx)
	if err != nil || rep.Imported != 1 {
		t.Fatalf("want the pack imported once the share is back, got %+v err=%v", rep, err)
	}
}
