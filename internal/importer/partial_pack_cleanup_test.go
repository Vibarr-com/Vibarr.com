package importer

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/events"
)

func TestPartlyImportedSeasonPackKeepsTheEpisodesNotImported(t *testing.T) {
	dir := t.TempDir()
	stageDir := filepath.Join(dir, "staging")
	mediaDir := filepath.Join(dir, "media")
	packDir := filepath.Join(stageDir, "Show.S01.1080p.WEB-DL")
	_ = os.MkdirAll(packDir, 0o755)
	_ = os.MkdirAll(mediaDir, 0o755)
	old := time.Now().Add(-time.Hour)
	for _, ep := range []string{"Show.S01E01.1080p.WEB-DL.mkv", "Show.S01E02.1080p.WEB-DL.mkv", "Show.S01E03.1080p.WEB-DL.mkv"} {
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
		// Metadata only knows episodes 1 and 2 so far.
		for ep := 1; ep <= 2; ep++ {
			if _, err := tx.ExecContext(ctx, "INSERT INTO episodes (title_id, season_number, episode_number, name, status, created_at, updated_at) VALUES (?, 1, ?, '', 'missing', ?, ?)", titleID, ep, now, now); err != nil {
				return err
			}
		}
		return nil
	})
	dl := downloads.NewService(dbm)
	client := builtInUsenet(t, dl, stageDir)
	storeOutcome(t, stageDir, downloads.CompletedDownload{ClientID: client.ID, ClientName: "Built-In", ExternalID: "vibarr_nzb_pack", Name: "Show.S01.1080p.WEB-DL", OutputPath: packDir, SizeBytes: 12288})
	item, _ := dl.CreateDownload(ctx, "Show.S01.1080p.WEB-DL", "usenet")
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, "UPDATE downloads SET title_id = ?, client_id = ?, client_name = 'Built-In', external_id = 'vibarr_nzb_pack' WHERE id = ?", titleID, client.ID, item.ID)
		return e
	})
	bus := events.NewBus(dbm)
	imp := New(dbm, dl, bus, Config{
		StagingDir: func(context.Context) string { return stageDir },
		MediaDir:   func(context.Context) string { return mediaDir },
	}, Options{StableFor: 0})
	rep, err := imp.Sweep(ctx)
	if err != nil || rep.Imported != 1 {
		t.Fatalf("sweep: %+v err=%v", rep, err)
	}
	if _, err := os.Stat(filepath.Join(packDir, "Show.S01E03.1080p.WEB-DL.mkv")); err != nil {
		t.Fatalf("the episode that was not imported must stay in the download folder: %v", err)
	}
	if len(rep.Results) != 1 || rep.Results[0].LeftBehind != 1 {
		t.Fatalf("the result should say one video was left behind, got %+v", rep.Results)
	}
	var level, dataJSON string
	if err := dbm.Activity.QueryRowContext(ctx,
		"SELECT level, data_json FROM events WHERE type = 'download.partially_imported' ORDER BY id DESC LIMIT 1",
	).Scan(&level, &dataJSON); err != nil {
		t.Fatalf("expected download.partially_imported activity event: %v", err)
	}
	if level != "warn" {
		t.Fatalf("expected warn level for download.partially_imported, got %q", level)
	}
	if !strings.Contains(dataJSON, `"left_behind":1`) || !strings.Contains(dataJSON, "left in the download folder") {
		t.Fatalf("expected left_behind count and note in event payload, got %s", dataJSON)
	}
}

func TestPartlyImportedSeasonPackImportedByHandKeepsTheRest(t *testing.T) {
	dir := t.TempDir()
	stageDir := filepath.Join(dir, "staging")
	mediaDir := filepath.Join(dir, "media")
	packDir := filepath.Join(stageDir, "Show.S01.1080p.WEB-DL")
	_ = os.MkdirAll(packDir, 0o755)
	_ = os.MkdirAll(mediaDir, 0o755)
	old := time.Now().Add(-time.Hour)
	for _, ep := range []string{"Show.S01E01.1080p.WEB-DL.mkv", "Show.S01E02.1080p.WEB-DL.mkv", "Show.S01E03.1080p.WEB-DL.mkv"} {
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
		// Metadata only knows episodes 1 and 2 so far.
		for ep := 1; ep <= 2; ep++ {
			if _, err := tx.ExecContext(ctx, "INSERT INTO episodes (title_id, season_number, episode_number, name, status, created_at, updated_at) VALUES (?, 1, ?, '', 'missing', ?, ?)", titleID, ep, now, now); err != nil {
				return err
			}
		}
		return nil
	})
	dl := downloads.NewService(dbm)
	client := builtInUsenet(t, dl, stageDir)
	storeOutcome(t, stageDir, downloads.CompletedDownload{ClientID: client.ID, ClientName: "Built-In", ExternalID: "vibarr_nzb_pack", Name: "Show.S01.1080p.WEB-DL", OutputPath: packDir, SizeBytes: 12288})
	item, _ := dl.CreateDownload(ctx, "Show.S01.1080p.WEB-DL", "usenet")
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, "UPDATE downloads SET title_id = ?, client_id = ?, client_name = 'Built-In', external_id = 'vibarr_nzb_pack' WHERE id = ?", titleID, client.ID, item.ID)
		return e
	})
	bus := events.NewBus(dbm)
	imp := New(dbm, dl, bus, Config{
		StagingDir: func(context.Context) string { return stageDir },
		MediaDir:   func(context.Context) string { return mediaDir },
	}, Options{StableFor: 0})
	res, err := imp.ImportByHand(ctx, item.ID, packDir)
	if err != nil || res.Status != "imported" {
		t.Fatalf("import by hand: %+v err=%v", res, err)
	}
	if _, err := os.Stat(filepath.Join(packDir, "Show.S01E03.1080p.WEB-DL.mkv")); err != nil {
		t.Fatalf("the episode that was not imported must stay in the download folder: %v", err)
	}
	if res.LeftBehind != 1 {
		t.Fatalf("the result should say one video was left behind, got %+v", res)
	}
	var level, dataJSON string
	if err := dbm.Activity.QueryRowContext(ctx,
		"SELECT level, data_json FROM events WHERE type = 'download.partially_imported' ORDER BY id DESC LIMIT 1",
	).Scan(&level, &dataJSON); err != nil {
		t.Fatalf("expected download.partially_imported activity event on hand import: %v", err)
	}
	if level != "warn" {
		t.Fatalf("expected warn level for download.partially_imported, got %q", level)
	}
	if !strings.Contains(dataJSON, `"left_behind":1`) || !strings.Contains(dataJSON, "left in the download folder") {
		t.Fatalf("expected left_behind count and note in event payload, got %s", dataJSON)
	}
}
