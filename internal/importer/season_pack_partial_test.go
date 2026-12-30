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

func TestPartialSeasonPackKeepsJobAndUnplacedEpisodes(t *testing.T) {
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
	imp := New(dbm, dl, nil, Config{
		StagingDir: func(context.Context) string { return stageDir },
		MediaDir:   func(context.Context) string { return mediaDir },
	}, Options{StableFor: 0})
	rep, err := imp.Sweep(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Imported != 1 || len(rep.Results) != 1 || rep.Results[0].LeftBehind != 1 {
		t.Fatalf("report = %+v", rep)
	}
	if _, err := os.Stat(filepath.Join(packDir, "Show.S01E03.1080p.WEB-DL.mkv")); err != nil {
		t.Fatalf("episode the library does not list yet was deleted after a partial season-pack import: %v", err)
	}
	assertJobKept(t, dl, "vibarr_nzb_pack")
	if _, err := os.Stat(filepath.Join(mediaDir, rep.Results[0].FinalPath)); err != nil {
		t.Fatalf("placed episodes missing: %v", err)
	}
}
