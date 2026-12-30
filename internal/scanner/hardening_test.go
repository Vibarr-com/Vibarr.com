package scanner_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/scanner"
	"github.com/vibarr/vibarr/internal/tv"
)

func TestRefreshSubMountGuardPreservesOfflineSubFolder(t *testing.T) {
	dir := t.TempDir()
	mediaRoot := filepath.Join(dir, "media")
	// Movies/ exists as an empty unmounted sub-folder while TV/ holds 10 live episodes.
	if err := os.MkdirAll(filepath.Join(mediaRoot, "Movies"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(mediaRoot, "TV", "Show", "Season 01"), 0o755); err != nil {
		t.Fatal(err)
	}

	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	ctx := context.Background()
	now := "2026-12-20T00:00:00Z"
	err = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		// 3 movies under Movies/ (all missing from disk because Movies/ is unmounted).
		for i := 1; i <= 3; i++ {
			res, err := tx.ExecContext(ctx,
				`INSERT INTO titles (media_type, tmdb_id, title, year, monitored, created_at, updated_at) VALUES ('movie', ?, ?, 2020, 1, ?, ?)`,
				2000+i, "Film", now, now)
			if err != nil {
				return err
			}
			mid, _ := res.LastInsertId()
			rel := filepath.ToSlash(filepath.Join("Movies", "Film"+string(rune('0'+i))+".mkv"))
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO slots (title_id, label, profile, edition, status, file_path, created_at, updated_at) VALUES (?, '1080p', 'any', 'Standard', 'available', ?, ?, ?)`,
				mid, rel, now, now); err != nil {
				return err
			}
		}
		// 10 live episodes under TV/ so missing ratio is 3/13 (23% < 25% global guard).
		res, err := tx.ExecContext(ctx,
			`INSERT INTO titles (media_type, tmdb_id, title, year, monitored, created_at, updated_at) VALUES ('tv', 5000, 'Show', 2020, 1, ?, ?)`,
			now, now)
		if err != nil {
			return err
		}
		tvID, _ := res.LastInsertId()
		for i := 1; i <= 10; i++ {
			rel := filepath.ToSlash(filepath.Join("TV", "Show", "Season 01", "Show.S01E0"+string(rune('0'+i%10))+".mkv"))
			if i == 10 {
				rel = "TV/Show/Season 01/Show.S01E10.mkv"
			}
			if err := os.WriteFile(filepath.Join(mediaRoot, filepath.FromSlash(rel)), make([]byte, 1024), 0o644); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO episodes (title_id, season_number, episode_number, status, file_path, created_at, updated_at) VALUES (?, 1, ?, 'available', ?, ?, ?)`,
				tvID, i, rel, now, now); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed: %v", err)
	}

	res, err := scanner.RefreshTrackedLibrary(ctx, dbm, []scanner.RefreshRoot{{Path: mediaRoot}})
	if err != nil {
		t.Fatalf("RefreshTrackedLibrary: %v", err)
	}
	if res.ClearedMissing != 0 {
		t.Fatalf("offline Movies/ sub-mount must not clear movie slots, got ClearedMissing=%d", res.ClearedMissing)
	}
	var avail int
	_ = dbm.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM slots WHERE status = 'available'").Scan(&avail)
	if avail != 3 {
		t.Fatalf("expected all 3 movie slots to stay available, got %d", avail)
	}
}

func TestRefreshMapsAnimeAbsoluteEpisode(t *testing.T) {
	dir := t.TempDir()
	mediaRoot := filepath.Join(dir, "media")
	animePath := filepath.Join(mediaRoot, "Anime", "[SubsPlease] Frieren - 29 [1080p].mkv")
	if err := os.MkdirAll(filepath.Dir(animePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(animePath, make([]byte, 2048), 0o644); err != nil {
		t.Fatal(err)
	}

	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	ctx := context.Background()
	sr, err := tv.NewService(dbm).AddSeries(ctx, tv.AddSeriesInput{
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

	res, err := scanner.RefreshTrackedLibrary(ctx, dbm, []scanner.RefreshRoot{{Path: mediaRoot}})
	if err != nil {
		t.Fatalf("RefreshTrackedLibrary: %v", err)
	}
	if res.Matched != 1 {
		t.Fatalf("expected 1 matched episode, got %+v", res)
	}

	var status string
	_ = dbm.ReadMain().QueryRowContext(ctx, "SELECT status FROM episodes WHERE id = ?", s2e1ID).Scan(&status)
	if status != "available" {
		t.Fatalf("expected S02E01 (absolute 29) to become available, got %q", status)
	}
	var fakeCount int
	_ = dbm.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM episodes WHERE season_number = 1 AND episode_number = 29").Scan(&fakeCount)
	if fakeCount != 0 {
		t.Fatalf("refresh must not create bogus S01E29 row, found %d", fakeCount)
	}
}

func TestParseAnimeRangeCapped(t *testing.T) {
	p := scanner.ParseFilename("Anime/[Grp] Show - 01 ~ 9999 [1080p].mkv", 1024*1024)
	if p.EpisodeEnd != 0 {
		t.Fatalf("unbounded anime range leaked into EpisodeEnd=%d (episode=%d)", p.EpisodeEnd, p.Episode)
	}
	cour := scanner.ParseFilename("[Kumo-raws] Bleach - Sennen Kessen-hen - 001 ~ 013 [1080p][BATCH].mkv", 1024*1024)
	if cour.Episode != 1 || cour.EpisodeEnd != 13 {
		t.Fatalf("expected 13-episode anime batch to parse Episode=1 EpisodeEnd=13, got Episode=%d EpisodeEnd=%d", cour.Episode, cour.EpisodeEnd)
	}
}

func TestImportCapsEpisodeEndAndSanitizesMetadata(t *testing.T) {
	dir := t.TempDir()
	mediaRoot := filepath.Join(dir, "media")
	epRel := "TV/Show/Season 01/Show.S01E01.1080p.mkv"
	full := filepath.Join(mediaRoot, filepath.FromSlash(epRel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, make([]byte, 2048), 0o644); err != nil {
		t.Fatal(err)
	}

	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	res, err := scanner.Import(context.Background(), dbm, nil, mediaRoot, []scanner.ImportItem{
		{
			RelPath:    epRel,
			Kind:       scanner.KindEpisode,
			Title:      "Show\x00\x07Name",
			Year:       2024,
			PosterURL:  "javascript:alert(1)",
			Season:     1,
			Episode:    1,
			EpisodeEnd: 500000,
		},
	})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if res.Imported != 1 {
		t.Fatalf("expected 1 imported item, got %+v", res)
	}
	var epCount int
	_ = dbm.ReadMain().QueryRow("SELECT COUNT(*) FROM episodes").Scan(&epCount)
	if epCount > 7 {
		t.Fatalf("episode_end must be capped at ep+6 (max 7 rows), got %d", epCount)
	}
	var storedTitle, storedPoster string
	_ = dbm.ReadMain().QueryRow("SELECT title, poster_url FROM titles LIMIT 1").Scan(&storedTitle, &storedPoster)
	if strings.ContainsAny(storedTitle, "\x00\x07") {
		t.Fatalf("control chars survived in title: %q", storedTitle)
	}
	if storedPoster != "" {
		t.Fatalf("unsafe poster_url must be rejected, got %q", storedPoster)
	}
}

func TestImportDoesNotLeaveOrphanTitleOrMergeConflictingTMDB(t *testing.T) {
	dir := t.TempDir()
	mediaRoot := filepath.Join(dir, "media")
	packRel := "TV/PackShow/PackShow.S01.1080p.WEB-DL.mkv"
	movie1Rel := "Movies/Dune.2021.1080p.mkv"
	movie2Rel := "Movies/Dune.Other.2021.1080p.mkv"
	for _, rel := range []string{packRel, movie1Rel, movie2Rel} {
		full := filepath.Join(mediaRoot, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, make([]byte, 2048), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	ctx := context.Background()
	// 1. Season-pack archive skipped must NOT create an orphan monitored title.
	resPack, err := scanner.Import(ctx, dbm, nil, mediaRoot, []scanner.ImportItem{
		{RelPath: packRel, Kind: scanner.KindEpisode, Title: "PackShow", Year: 2024},
	})
	if err != nil {
		t.Fatalf("Import pack: %v", err)
	}
	if len(resPack.Skipped) != 1 {
		t.Fatalf("expected season pack skipped, got %+v", resPack)
	}
	var cnt int
	_ = dbm.ReadMain().QueryRow("SELECT COUNT(*) FROM titles").Scan(&cnt)
	if cnt != 0 {
		t.Fatalf("skipped season pack left behind %d orphan title rows", cnt)
	}

	// 2. Import first Dune (2021) with TMDB 438631, then attempt importing same path under a different title.
	_, err = scanner.Import(ctx, dbm, nil, mediaRoot, []scanner.ImportItem{
		{RelPath: movie1Rel, Kind: scanner.KindMovie, TMDBID: 438631, Title: "Dune", Year: 2021},
	})
	if err != nil {
		t.Fatalf("Import movie1: %v", err)
	}
	resDup, err := scanner.Import(ctx, dbm, nil, mediaRoot, []scanner.ImportItem{
		{RelPath: movie1Rel, Kind: scanner.KindMovie, TMDBID: 777777, Title: "Totally Different", Year: 2021},
	})
	if err != nil {
		t.Fatalf("Import dup: %v", err)
	}
	if len(resDup.Errors) != 1 {
		t.Fatalf("expected conflict error for already-owned path, got %+v", resDup)
	}
	_ = dbm.ReadMain().QueryRow("SELECT COUNT(*) FROM titles").Scan(&cnt)
	if cnt != 1 {
		t.Fatalf("rejected already-owned import left orphan title, count=%d", cnt)
	}

	// 3. Importing another file with same title+year but DIFFERENT TMDB ID must NOT merge into 438631.
	resOther, err := scanner.Import(ctx, dbm, nil, mediaRoot, []scanner.ImportItem{
		{RelPath: movie2Rel, Kind: scanner.KindMovie, TMDBID: 999999, Title: "Dune", Year: 2021},
	})
	if err != nil {
		t.Fatalf("Import movie2: %v", err)
	}
	if resOther.Imported != 1 {
		t.Fatalf("expected distinct TMDB title imported, got %+v", resOther)
	}
	_ = dbm.ReadMain().QueryRow("SELECT COUNT(*) FROM titles").Scan(&cnt)
	if cnt != 2 {
		t.Fatalf("distinct TMDB IDs with same title+year must not merge, got %d titles", cnt)
	}
}

func TestRefreshDoesNotFulfillRequestWithWrongYearRemake(t *testing.T) {
	dir := t.TempDir()
	mediaRoot := filepath.Join(dir, "media")
	file1984 := filepath.Join(mediaRoot, "Movies", "Dune (1984)", "Dune.1984.1080p.mkv")
	if err := os.MkdirAll(filepath.Dir(file1984), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file1984, make([]byte, 2048), 0o644); err != nil {
		t.Fatal(err)
	}

	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	ctx := context.Background()
	now := "2026-12-20T00:00:00Z"
	err = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			`INSERT INTO titles (media_type, tmdb_id, title, year, monitored, created_at, updated_at) VALUES ('movie', 841, 'Dune', 1984, 1, ?, ?)`,
			now, now)
		if err != nil {
			return err
		}
		id1984, _ := res.LastInsertId()
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO slots (title_id, label, profile, edition, status, file_path, created_at, updated_at) VALUES (?, '1080p', 'any', 'Standard', 'available', 'Movies/Dune (1984)/Dune.1984.1080p.mkv', ?, ?)`,
			id1984, now, now); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx,
			`INSERT INTO requests (user_id, requested_by, media_type, tmdb_id, title, year, status, notes, created_at, updated_at) VALUES (1, 'owner', 'movie', 438631, 'Dune', 2021, 'approved', '', ?, ?)`,
			now, now)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	res, err := scanner.RefreshTrackedLibrary(ctx, dbm, []scanner.RefreshRoot{{Path: mediaRoot}})
	if err != nil {
		t.Fatal(err)
	}
	if res.RequestsFulfilled != 0 {
		t.Fatalf("Dune (1984) must not fulfill approved request for Dune (2021), got %+v", res)
	}
	var status string
	_ = dbm.ReadMain().QueryRow("SELECT status FROM requests LIMIT 1").Scan(&status)
	if status != "approved" {
		t.Fatalf("expected request status to stay approved, got %q", status)
	}
}
