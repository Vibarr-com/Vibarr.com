package importer

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/tv"
)

func TestSeasonPackMultiEpisodeAndObfuscatedImport(t *testing.T) {
	dir := t.TempDir()
	stageDir := filepath.Join(dir, "staging")
	mediaDir := filepath.Join(dir, "media")
	packDir := filepath.Join(stageDir, "Severance.S01.1080p.WEB-DL")
	obfSub := filepath.Join(packDir, "Severance.S01E03.1080p.WEB-DL")
	if err := os.MkdirAll(obfSub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Multi-episode double-feature premiere (S01E01-E02) + obfuscated Usenet E03 inside named folder
	if err := os.WriteFile(filepath.Join(packDir, "Severance.S01E01E02.1080p.WEB-DL.mkv"), make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(obfSub, "9f8e7d6c5b4a3210fedcba9876543210.mkv"), make([]byte, 2048), 0o644); err != nil {
		t.Fatal(err)
	}

	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	ctx := context.Background()
	tvSvc := tv.NewService(dbm)
	dl := downloads.NewService(dbm)
	ser, err := tvSvc.AddSeries(ctx, tv.AddSeriesInput{Title: "Severance", Year: 2022, InitialSeasons: 1, EpsPerSeason: 3})
	if err != nil {
		t.Fatal(err)
	}
	item, err := dl.CreateDownload(ctx, "Severance.S01.1080p.WEB-DL", "usenet")
	if err != nil {
		t.Fatal(err)
	}
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, "UPDATE downloads SET title_id = ?, episode_id = ? WHERE id = ?", ser.ID, ser.Episodes[0].ID, item.ID)
		return e
	})

	imp := New(dbm, dl, nil, Config{
		StagingDir: func(context.Context) string { return stageDir },
		MediaDir:   func(context.Context) string { return mediaDir },
	}, Options{StableFor: 0})

	res, err := imp.ImportOne(ctx, item.ID, packDir)
	if err != nil || res.Status != "imported" {
		t.Fatalf("ImportOne failed: res=%+v err=%v", res, err)
	}

	rows, err := dbm.Main.QueryContext(ctx, "SELECT episode_number, status, file_path FROM episodes WHERE title_id = ? ORDER BY episode_number ASC", ser.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	paths := map[int]string{}
	for rows.Next() {
		var ep int
		var st, fp string
		if err := rows.Scan(&ep, &st, &fp); err != nil {
			t.Fatal(err)
		}
		if st != "available" {
			t.Fatalf("episode %d status = %q, want available", ep, st)
		}
		paths[ep] = fp
	}
	if !strings.Contains(paths[1], "S01E01-E02") || paths[1] != paths[2] {
		t.Fatalf("expected E01 and E02 to share S01E01-E02 file, got E01=%q E02=%q", paths[1], paths[2])
	}
	if !strings.Contains(paths[3], "S01E03") {
		t.Fatalf("expected obfuscated E03 imported cleanly as S01E03, got %q", paths[3])
	}
}
