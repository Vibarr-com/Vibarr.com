package importer

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/tv"
)

func TestImportSeasonPackMatchesAnimeAbsoluteNumbersAcrossSeasons(t *testing.T) {
	dir := t.TempDir()
	stageRoot := filepath.Join(dir, "staging")
	mediaRoot := filepath.Join(dir, "media")
	packDir := filepath.Join(stageRoot, "[SubsPlease] Frieren S02 Batch (29-30) [1080p]")
	if err := os.MkdirAll(packDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(mediaRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	mkvHdr := append([]byte{0x1A, 0x45, 0xDF, 0xA3}, make([]byte, 4096)...)
	if err := os.WriteFile(filepath.Join(packDir, "[SubsPlease] Frieren - 29 [1080p].mkv"), mkvHdr, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(packDir, "[SubsPlease] Frieren - 30 [1080p].mkv"), mkvHdr, 0o644); err != nil {
		t.Fatal(err)
	}

	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	ctx := context.Background()
	tvSvc := tv.NewService(dbm)
	dlSvc := downloads.NewService(dbm)

	sr, err := tvSvc.AddSeries(ctx, tv.AddSeriesInput{
		Title: "Frieren", Year: 2023, InitialSeasons: 2, EpsPerSeason: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Assign absolute numbers 29 and 30 to Season 2 Episodes 1 and 2.
	var s2e1ID, s2e2ID int64
	for _, ep := range sr.Episodes {
		if ep.SeasonNumber == 2 && ep.EpisodeNumber == 1 {
			s2e1ID = ep.ID
			_, _ = dbm.Main.ExecContext(ctx, "UPDATE episodes SET absolute_number = 29 WHERE id = ?", ep.ID)
		}
		if ep.SeasonNumber == 2 && ep.EpisodeNumber == 2 {
			s2e2ID = ep.ID
			_, _ = dbm.Main.ExecContext(ctx, "UPDATE episodes SET absolute_number = 30 WHERE id = ?", ep.ID)
		}
	}
	if s2e1ID == 0 || s2e2ID == 0 {
		t.Fatal("failed to locate S02E01/S02E02 rows")
	}

	dlItem, err := dlSvc.CreateDownloadForTarget(ctx,
		downloads.DownloadTarget{TitleID: &sr.ID, EpisodeID: s2e1ID},
		"[SubsPlease] Frieren S02 Batch", "usenet",
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dbm.Main.ExecContext(ctx, "UPDATE downloads SET state = 'completed', staging_path = ? WHERE id = ?", packDir, dlItem.ID); err != nil {
		t.Fatal(err)
	}

	imp := New(dbm, dlSvc, nil, Config{
		StagingDir: func(context.Context) string { return stageRoot },
		MediaDir:   func(context.Context) string { return mediaRoot },
	}, Options{StableFor: 0})
	res, err := imp.ImportOne(ctx, dlItem.ID, packDir)
	if err != nil || res.Status != "imported" {
		t.Fatalf("expected anime S02 pack imported via absolute numbers, got res=%+v err=%v", res, err)
	}

	var p1, p2 string
	_ = dbm.Main.QueryRowContext(ctx, "SELECT file_path FROM episodes WHERE id = ?", s2e1ID).Scan(&p1)
	_ = dbm.Main.QueryRowContext(ctx, "SELECT file_path FROM episodes WHERE id = ?", s2e2ID).Scan(&p2)
	if !strings.Contains(p1, "Season 02") || !strings.Contains(p2, "Season 02") {
		t.Fatalf("expected S02E01 and S02E02 placed in Season 02 via absolute_number lookup, got p1=%q p2=%q", p1, p2)
	}
}
