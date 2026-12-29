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

func TestImportSeasonPackExplicitAnimeSeasonDoesNotOverwriteSeasonOne(t *testing.T) {
	dir := t.TempDir()
	stageRoot := filepath.Join(dir, "staging")
	mediaRoot := filepath.Join(dir, "media")
	packDir := filepath.Join(stageRoot, "[SubsPlease] Jujutsu Kaisen S2 Batch [1080p]")
	if err := os.MkdirAll(packDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(mediaRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	mkvHdr := append([]byte{0x1A, 0x45, 0xDF, 0xA3}, make([]byte, 4096)...)
	for _, name := range []string{
		"[SubsPlease] Jujutsu Kaisen S2 - 01 [1080p].mkv",
		"[SubsPlease] Jujutsu Kaisen S2 - 02 [1080p].mkv",
	} {
		if err := os.WriteFile(filepath.Join(packDir, name), mkvHdr, 0o644); err != nil {
			t.Fatal(err)
		}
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
		Title: "Jujutsu Kaisen", Year: 2020, InitialSeasons: 2, EpsPerSeason: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	var s1e1ID, s2e1ID, s2e2ID int64
	for _, ep := range sr.Episodes {
		switch {
		case ep.SeasonNumber == 1 && ep.EpisodeNumber == 1:
			s1e1ID = ep.ID
			_, _ = dbm.Main.ExecContext(ctx, "UPDATE episodes SET absolute_number = 1 WHERE id = ?", ep.ID)
		case ep.SeasonNumber == 1 && ep.EpisodeNumber == 2:
			_, _ = dbm.Main.ExecContext(ctx, "UPDATE episodes SET absolute_number = 2 WHERE id = ?", ep.ID)
		case ep.SeasonNumber == 2 && ep.EpisodeNumber == 1:
			s2e1ID = ep.ID
			_, _ = dbm.Main.ExecContext(ctx, "UPDATE episodes SET absolute_number = 25 WHERE id = ?", ep.ID)
		case ep.SeasonNumber == 2 && ep.EpisodeNumber == 2:
			s2e2ID = ep.ID
			_, _ = dbm.Main.ExecContext(ctx, "UPDATE episodes SET absolute_number = 26 WHERE id = ?", ep.ID)
		}
	}

	dlItem, err := dlSvc.CreateDownloadForTarget(ctx,
		downloads.DownloadTarget{TitleID: &sr.ID, EpisodeID: s2e1ID},
		"[SubsPlease] Jujutsu Kaisen S2 Batch", "usenet",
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
		t.Fatalf("expected S2 anime batch imported, got res=%+v err=%v", res, err)
	}

	var s1Path, s2e1Path, s2e2Path string
	_ = dbm.Main.QueryRowContext(ctx, "SELECT file_path FROM episodes WHERE id = ?", s1e1ID).Scan(&s1Path)
	_ = dbm.Main.QueryRowContext(ctx, "SELECT file_path FROM episodes WHERE id = ?", s2e1ID).Scan(&s2e1Path)
	_ = dbm.Main.QueryRowContext(ctx, "SELECT file_path FROM episodes WHERE id = ?", s2e2ID).Scan(&s2e2Path)
	if s1Path != "" {
		t.Fatalf("S2 anime batch overwrote S01E01 with %q", s1Path)
	}
	if !strings.Contains(s2e1Path, "Season 02") || !strings.Contains(s2e2Path, "Season 02") {
		t.Fatalf("expected S02E01/S02E02 placed in Season 02, got %q and %q", s2e1Path, s2e2Path)
	}
}

func TestImportSingleTitleLevelAnimeAbsoluteAndDailyEpisode(t *testing.T) {
	dir := t.TempDir()
	stageRoot := filepath.Join(dir, "staging")
	mediaRoot := filepath.Join(dir, "media")
	if err := os.MkdirAll(stageRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(mediaRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	mkvHdr := append([]byte{0x1A, 0x45, 0xDF, 0xA3}, make([]byte, 4096)...)

	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	ctx := context.Background()
	tvSvc := tv.NewService(dbm)
	dlSvc := downloads.NewService(dbm)
	imp := New(dbm, dlSvc, nil, Config{
		StagingDir: func(context.Context) string { return stageRoot },
		MediaDir:   func(context.Context) string { return mediaRoot },
	}, Options{StableFor: 0})

	// 1. Title-level single-file anime download matched via absolute_number across seasons.
	anime, err := tvSvc.AddSeries(ctx, tv.AddSeriesInput{
		Title: "Frieren", Year: 2023, InitialSeasons: 2, EpsPerSeason: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	var animeS2E1 int64
	for _, ep := range anime.Episodes {
		if ep.SeasonNumber == 2 && ep.EpisodeNumber == 1 {
			animeS2E1 = ep.ID
			_, _ = dbm.Main.ExecContext(ctx, "UPDATE episodes SET absolute_number = 29 WHERE id = ?", ep.ID)
		}
	}
	animeFile := filepath.Join(stageRoot, "[SubsPlease] Frieren - 29 [1080p].mkv")
	if err := os.WriteFile(animeFile, mkvHdr, 0o644); err != nil {
		t.Fatal(err)
	}
	dlAnime, err := dlSvc.CreateDownloadForTarget(ctx,
		downloads.DownloadTarget{TitleID: &anime.ID},
		"[SubsPlease] Frieren - 29 [1080p]", "usenet",
	)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = dbm.Main.ExecContext(ctx, "UPDATE downloads SET state = 'completed', staging_path = ? WHERE id = ?", animeFile, dlAnime.ID)
	res, err := imp.ImportOne(ctx, dlAnime.ID, animeFile)
	if err != nil || res.Status != "imported" {
		t.Fatalf("anime single import failed: res=%+v err=%v", res, err)
	}
	var animePath, animeStatus string
	_ = dbm.Main.QueryRowContext(ctx, "SELECT file_path, status FROM episodes WHERE id = ?", animeS2E1).Scan(&animePath, &animeStatus)
	if animeStatus != "available" || !strings.Contains(animePath, "Season 02") {
		t.Fatalf("anime S02E01 not matched by absolute_number on title-level import: status=%q path=%q target=%q", animeStatus, animePath, res.FinalPath)
	}

	// 2. Title-level single-file daily show download matched via air_date.
	daily, err := tvSvc.AddSeries(ctx, tv.AddSeriesInput{
		Title: "The Daily Show", Year: 1996, InitialSeasons: 1, EpsPerSeason: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	dailyEpID := daily.Episodes[1].ID
	_, _ = dbm.Main.ExecContext(ctx, "UPDATE episodes SET air_date = '2026-12-11' WHERE id = ?", dailyEpID)

	dailyFile := filepath.Join(stageRoot, "The.Daily.Show.2026.12.11.1080p.WEB-DL.mkv")
	if err := os.WriteFile(dailyFile, mkvHdr, 0o644); err != nil {
		t.Fatal(err)
	}
	dlDaily, err := dlSvc.CreateDownloadForTarget(ctx,
		downloads.DownloadTarget{TitleID: &daily.ID},
		"The.Daily.Show.2026.12.11.1080p.WEB-DL", "usenet",
	)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = dbm.Main.ExecContext(ctx, "UPDATE downloads SET state = 'completed', staging_path = ? WHERE id = ?", dailyFile, dlDaily.ID)
	res2, err := imp.ImportOne(ctx, dlDaily.ID, dailyFile)
	if err != nil || res2.Status != "imported" {
		t.Fatalf("daily single import failed: res=%+v err=%v", res2, err)
	}
	var dailyPath, dailyStatus string
	_ = dbm.Main.QueryRowContext(ctx, "SELECT file_path, status FROM episodes WHERE id = ?", dailyEpID).Scan(&dailyPath, &dailyStatus)
	if dailyStatus != "available" || !strings.Contains(dailyPath, "S01E02") {
		t.Fatalf("daily episode not matched by air_date on title-level import: status=%q path=%q target=%q", dailyStatus, dailyPath, res2.FinalPath)
	}
}
