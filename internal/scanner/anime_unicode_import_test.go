package scanner_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/scanner"
	"github.com/vibarr/vibarr/internal/tv"
)

func TestImportLocalMatchesAnimeAbsoluteAndUnicodeTitles(t *testing.T) {
	dir := t.TempDir()
	mediaRoot := filepath.Join(dir, "media")
	if err := os.MkdirAll(filepath.Join(mediaRoot, "Anime"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(mediaRoot, "Movies"), 0o755); err != nil {
		t.Fatal(err)
	}
	mkvHdr := append([]byte{0x1A, 0x45, 0xDF, 0xA3}, make([]byte, 2048)...)
	animeRel := "Anime/[SubsPlease] Frieren - 29 [1080p].mkv"
	if err := os.WriteFile(filepath.Join(mediaRoot, animeRel), mkvHdr, 0o644); err != nil {
		t.Fatal(err)
	}
	nfdRel := "Movies/Cafe\u0301 Society (2016) 1080p.mkv"
	if err := os.WriteFile(filepath.Join(mediaRoot, nfdRel), mkvHdr, 0o644); err != nil {
		t.Fatal(err)
	}

	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	ctx := context.Background()
	tvSvc := tv.NewService(dbm)
	sr, err := tvSvc.AddSeries(ctx, tv.AddSeriesInput{
		Title: "Frieren", Year: 2023, InitialSeasons: 2, EpsPerSeason: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	var s2e1ID int64
	for _, ep := range sr.Episodes {
		if ep.SeasonNumber == 2 && ep.EpisodeNumber == 1 {
			s2e1ID = ep.ID
			_, _ = dbm.Main.ExecContext(ctx, "UPDATE episodes SET absolute_number = 29 WHERE id = ?", ep.ID)
		}
	}

	// Pre-seed NFC movie title "Café Society" (2016) so importing NFD "Cafe\u0301 Society" merges into it.
	if _, err := dbm.Main.ExecContext(ctx,
		"INSERT INTO titles (media_type, title, year, monitored, created_at, updated_at) VALUES ('movie', ?, 2016, 1, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')",
		"Caf\u00e9 Society",
	); err != nil {
		t.Fatal(err)
	}

	res, err := scanner.Import(ctx, dbm, nil, mediaRoot, []scanner.ImportItem{
		{RelPath: animeRel, Kind: scanner.KindEpisode, Title: "Frieren", Year: 2023},
		{RelPath: nfdRel, Kind: scanner.KindMovie, Title: "Cafe\u0301 Society", Year: 2016},
	})
	if err != nil {
		t.Fatalf("scanner.Import: %v", err)
	}
	if res.Imported != 2 {
		t.Fatalf("expected 2 imported, got %+v", res)
	}

	var epStatus, epPath string
	_ = dbm.Main.QueryRowContext(ctx, "SELECT status, file_path FROM episodes WHERE id = ?", s2e1ID).Scan(&epStatus, &epPath)
	if epStatus != "available" || epPath != animeRel {
		t.Fatalf("expected anime absolute #29 to update existing S02E01, got status=%q path=%q", epStatus, epPath)
	}

	var movieCount int
	_ = dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM titles WHERE media_type = 'movie' AND year = 2016").Scan(&movieCount)
	if movieCount != 1 {
		t.Fatalf("expected NFD and NFC movie titles to merge into 1 row, got %d", movieCount)
	}
}
