package scanner_test

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/scanner"
)

func TestParseFilename(t *testing.T) {
	cases := []struct {
		path    string
		kind    scanner.Kind
		title   string
		year    int
		season  int
		episode int
		epEnd   int
		tmdbID  int64
	}{
		{"Movies/2001 A Space Odyssey (1968).mkv", scanner.KindMovie, "2001 A Space Odyssey", 1968, 0, 0, 0, 0},
		{"Movies/Blade Runner - 2049.mkv", scanner.KindMovie, "Blade Runner - 2049", 0, 0, 0, 0, 0},
		{"Movies/Blade Runner 2049 (2017) 2160p REMUX.mkv", scanner.KindMovie, "Blade Runner 2049", 2017, 0, 0, 0, 0},
		{"Movies/Action.Flick.2024.1920x1080.x264.mkv", scanner.KindMovie, "Action Flick", 2024, 0, 0, 0, 0},
		{"Movies/Dune (2021) {tmdb-438631}/movie.mkv", scanner.KindMovie, "Dune", 2021, 0, 0, 0, 438631},
		{"TV/Severance/Season 01/Severance.S01E02.1080p.WEB-DL.mkv", scanner.KindEpisode, "Severance", 0, 1, 2, 0, 0},
		{"TV/Severance/Season 01/Severance.S01E01-E02.mkv", scanner.KindEpisode, "Severance", 0, 1, 1, 2, 0},
		{"TV/Severance/Season 01/S01E03.mkv", scanner.KindEpisode, "Severance", 0, 1, 3, 0, 0},
		{"Anime/[SubsPlease] Frieren - 01 [1080p].mkv", scanner.KindEpisode, "Frieren", 0, 1, 1, 0, 0},
	}

	for _, tc := range cases {
		got := scanner.ParseFilename(tc.path, 2*1024*1024*1024)
		if got.Kind != tc.kind || got.Title != tc.title || got.Year != tc.year ||
			got.Season != tc.season || got.Episode != tc.episode || got.EpisodeEnd != tc.epEnd || got.TMDBID != tc.tmdbID {
			t.Errorf("ParseFilename(%q) = %+v, want kind=%s title=%q year=%d S%dE%d-%d tmdb=%d",
				tc.path, got, tc.kind, tc.title, tc.year, tc.season, tc.episode, tc.epEnd, tc.tmdbID)
		}
	}
}

func TestWalkSkipsSamplesCreatorsAndSymlinkEscapes(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()

	writeDummy := func(p string) {
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte("video-data-placeholder"), 0o644); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}
	writeDummy(filepath.Join(root, "Movies", "Dune (2021)", "Dune.2021.2160p.REMUX.mkv"))
	writeDummy(filepath.Join(root, "Movies", "Dune (2021)", "dune-sample.mkv"))
	writeDummy(filepath.Join(root, "Movies", "Trailers", "dune-trailer.mp4"))
	writeDummy(filepath.Join(root, "Creators", "mkbhd", "clip.mkv"))
	writeDummy(filepath.Join(outside, "secret.mkv"))

	if runtime.GOOS != "windows" {
		if err := os.Symlink(filepath.Join(outside, "secret.mkv"), filepath.Join(root, "Movies", "escape.mkv")); err != nil {
			t.Fatalf("symlink: %v", err)
		}
	}

	cands, stats, err := scanner.Walk(context.Background(), root, scanner.WalkOptions{})
	if err != nil {
		t.Fatalf("Walk: %v", err)
	}
	if len(cands) != 1 || cands[0].RelPath != "Movies/Dune (2021)/Dune.2021.2160p.REMUX.mkv" {
		t.Fatalf("expected only Dune.2021.2160p.REMUX.mkv, got %+v", cands)
	}
	if stats.SkippedCreators < 1 {
		t.Fatalf("expected Creators/ skipped, stats=%+v", stats)
	}
	if stats.SkippedSample < 2 {
		t.Fatalf("expected sample + trailer skipped, stats=%+v", stats)
	}
	if runtime.GOOS != "windows" && stats.SkippedSymlinkEscape != 1 {
		t.Fatalf("expected 1 symlink escape skipped, stats=%+v", stats)
	}
}

func TestImportIsIdempotentAndReverifiesPaths(t *testing.T) {
	root := t.TempDir()
	dbDir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dbDir, "vibarr.db"), filepath.Join(dbDir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	moviePath := filepath.Join(root, "Movies", "Dune (2021)", "Dune.2021.2160p.REMUX.mkv")
	epPath := filepath.Join(root, "TV", "Severance", "Season 01", "Severance.S01E02.1080p.WEB-DL.mkv")
	_ = os.MkdirAll(filepath.Dir(moviePath), 0o755)
	_ = os.MkdirAll(filepath.Dir(epPath), 0o755)
	_ = os.WriteFile(moviePath, []byte("1234567890"), 0o644)
	_ = os.WriteFile(epPath, []byte("123456789012345"), 0o644)

	items := []scanner.ImportItem{
		{RelPath: "Movies/Dune (2021)/Dune.2021.2160p.REMUX.mkv", Kind: scanner.KindMovie, TMDBID: 438631, Title: "Dune", Year: 2021, SlotLabel: "2160p Remux"},
		{RelPath: "TV/Severance/Season 01/Severance.S01E02.1080p.WEB-DL.mkv", Kind: scanner.KindEpisode, Title: "Severance", Season: 1, Episode: 2},
		{RelPath: "../../etc/passwd", Kind: scanner.KindMovie, Title: "Escape"},
	}

	ctx := context.Background()
	res1, err := scanner.Import(ctx, dbm, nil, root, items)
	if err != nil {
		t.Fatalf("Import 1: %v", err)
	}
	if res1.Imported != 2 || len(res1.Errors) != 1 {
		t.Fatalf("unexpected res1: %+v", res1)
	}

	// Second import of identical items must be completely idempotent (0 new imports, 2 skipped)
	res2, err := scanner.Import(ctx, dbm, nil, root, items[:2])
	if err != nil {
		t.Fatalf("Import 2: %v", err)
	}
	if res2.Imported != 0 || len(res2.Skipped) != 2 {
		t.Fatalf("expected 0 imported and 2 skipped on re-import, got %+v", res2)
	}

	// Verify stored file_path is media_dir-relative and file_size_bytes matches disk
	var fp string
	var sz int64
	if err := dbm.Main.QueryRowContext(ctx, "SELECT file_path, file_size_bytes FROM slots LIMIT 1").Scan(&fp, &sz); err != nil {
		t.Fatalf("query slot: %v", err)
	}
	if fp != "Movies/Dune (2021)/Dune.2021.2160p.REMUX.mkv" || sz != 10 {
		t.Fatalf("unexpected slot stored: fp=%q sz=%d", fp, sz)
	}
}

func TestParseFilenameEdgeCases(t *testing.T) {
	// 1. S01E01.3.Days.Later must NOT parse as episodes 1..3
	ep := scanner.ParseFilename("TV/Show/Show.S01E01.3.Days.Later.1080p.WEB-DL.mkv", 1024)
	if ep.Kind != scanner.KindEpisode || ep.Season != 1 || ep.Episode != 1 || ep.EpisodeEnd != 0 {
		t.Fatalf("expected single episode S01E01 (EpisodeEnd=0), got %+v", ep)
	}

	// Explicit range S01E01-E02 still works
	multi := scanner.ParseFilename("TV/Show/Show.S01E01-E02.1080p.mkv", 1024)
	if multi.Episode != 1 || multi.EpisodeEnd != 2 {
		t.Fatalf("expected S01E01-E02, got %+v", multi)
	}

	// 2. Multi-season batch pack "(Seasons 1-4 + Extras)"
	pack := scanner.ParseFilename("Black Clover (Seasons 1-4 + Extras) 1080p BluRay.mkv", 1024)
	if pack.Kind != scanner.KindEpisode || !pack.IsSeasonPack || pack.Season != 1 || pack.SeasonEnd != 4 || pack.Title != "Black Clover" {
		t.Fatalf("expected Black Clover seasons 1-4 pack, got %+v", pack)
	}

	// 3. Single-season pack "Severance.S02.2160p.WEB-DL"
	sp := scanner.ParseFilename("Severance.S02.2160p.WEB-DL.mkv", 1024)
	if sp.Kind != scanner.KindEpisode || !sp.IsSeasonPack || sp.Season != 2 || sp.Title != "Severance" {
		t.Fatalf("expected Severance S02 season pack, got %+v", sp)
	}

	// 4. Pipe-separated alternate titles
	alt := scanner.ParseFilename("Shingeki no Kyojin | Attack on Titan S04E01 1080p.mkv", 1024)
	if alt.Title != "Shingeki no Kyojin" || len(alt.AltTitles) != 1 || alt.AltTitles[0] != "Attack on Titan" {
		t.Fatalf("expected split alt title, got %+v", alt)
	}

	// 5. {edition-...} tag extracted cleanly without corrupting movie title
	ed := scanner.ParseFilename("Blade Runner (1982) {edition-Final Cut} 2160p REMUX.mkv", 1024)
	if ed.Title != "Blade Runner" || ed.Year != 1982 || ed.Edition != "Final Cut" {
		t.Fatalf("expected clean Blade Runner Final Cut, got %+v", ed)
	}
}

func TestCycle40ScannerParsingFixes(t *testing.T) {
	// 1. Triple-episode file S01E01E02E03 parses as E01-E03 (not a Movie!).
	p3 := scanner.ParseFilename("TV/Lost/Lost.S01E01E02E03.1080p.BluRay.mkv", 5e9)
	if p3.Kind != scanner.KindEpisode || p3.Season != 1 || p3.Episode != 1 || p3.EpisodeEnd != 3 {
		t.Fatalf("expected S01E01E02E03 -> episode 1..3, got %+v", p3)
	}
	// Dotted multi-episode S01E01.E02
	pDot := scanner.ParseFilename("TV/Lost/Lost.S01E01.E02.1080p.WEB-DL.mkv", 3e9)
	if pDot.Kind != scanner.KindEpisode || pDot.Episode != 1 || pDot.EpisodeEnd != 2 {
		t.Fatalf("expected S01E01.E02 -> episode 1..2, got %+v", pDot)
	}

	// 2. Anime "[SubsPlease] Show S2 - 05 [1080p]" parses Season=2, Episode=5, Title="Show" (NOT Season 1 or Seasons 2-5!).
	pAni := scanner.ParseFilename("[SubsPlease] Jujutsu Kaisen S2 - 05 [1080p].mkv", 1.4e9)
	if pAni.Kind != scanner.KindEpisode || pAni.Season != 2 || pAni.Episode != 5 || pAni.Title != "Jujutsu Kaisen" {
		t.Fatalf("expected Jujutsu Kaisen S2 ep 5, got %+v", pAni)
	}

	// 3. Unbracketed "Show S2 - 05" must NOT be misparsed as Seasons 2-5 pack!
	pNoPack := scanner.ParseFilename("Show S2 - 05 1080p.mkv", 1e9)
	if pNoPack.IsSeasonPack && pNoPack.SeasonEnd == 5 {
		t.Fatalf("Show S2 - 05 must NOT be misparsed as Seasons 2-5: %+v", pNoPack)
	}

	// 4. Bare year in TV show title "Doctor.Who.2005.S01E01.1080p.mkv" -> Title="Doctor Who", Year=2005!
	pDW := scanner.ParseFilename("Doctor.Who.2005.S01E01.Rose.1080p.BluRay.mkv", 2e9)
	if pDW.Title != "Doctor Who" || pDW.Year != 2005 || pDW.Season != 1 || pDW.Episode != 1 {
		t.Fatalf("expected Doctor Who (2005) S01E01, got %+v", pDW)
	}

	// 5. Specials S00E01 parse with Season=0, Episode=1.
	pSp := scanner.ParseFilename("Doctor.Who.2005.S00E01.Christmas.Special.1080p.mkv", 2e9)
	if pSp.Kind != scanner.KindEpisode || pSp.Season != 0 || pSp.Episode != 1 {
		t.Fatalf("expected S00E01 special, got %+v", pSp)
	}
}
