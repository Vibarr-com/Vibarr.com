package scanner

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestCycle59NumericAndYearInTitleMovies(t *testing.T) {
	cases := []struct {
		path  string
		title string
		year  int
	}{
		{"2001.A.Space.Odyssey.1968.1080p.BluRay.x264.mkv", "2001 A Space Odyssey", 1968},
		{"Movies/2001 A Space Odyssey (1968)/2001 A Space Odyssey (1968) 2160p.mkv", "2001 A Space Odyssey", 1968},
		{"Blade.Runner.2049.2017.2160p.UHD.BluRay.mkv", "Blade Runner 2049", 2017},
		{"Blade Runner 2049 (2017).mkv", "Blade Runner 2049", 2017},
		{"Blade.Runner.2049.mkv", "Blade Runner 2049", 0},
		{"1917.2019.1080p.WEB-DL.mkv", "1917", 2019},
		{"1917 (2019).mkv", "1917", 2019},
		{"300.2006.1080p.BluRay.mkv", "300", 2006},
		{"2012.2009.720p.BluRay.mkv", "2012", 2009},
		{"2012 (2009).mkv", "2012", 2009},
		{"1984.1984.mkv", "1984", 1984},
		{"Movies/2012/2012.mkv", "2012", 0},
		// Cycle 59: a filename without a year inherits the year of its matching "Title (Year)" folder.
		{"300 (2006)/300.mkv", "300", 2006},
		{"Movies/1984 (1984)/1984.mkv", "1984", 1984},
		{"Movies/Inception (2010)/Inception.mkv", "Inception", 2010},
		{"Movies/Blade Runner 2049 (2017)/Blade.Runner.2049.mkv", "Blade Runner 2049", 2017},
		{"Movies/2001 - A Space Odyssey (1968)/2001.A.Space.Odyssey.mkv", "2001 A Space Odyssey", 1968},
		{"Movies/Dune (2021) {tmdb-438631}/Dune.mkv", "Dune", 2021},
		// Cycle 59: a title-number that looks like a year is restored when the folder disagrees.
		{"Movies/Wonder Woman 1984 (2020)/Wonder.Woman.1984.mkv", "Wonder Woman 1984", 2020},
		// An unrelated folder never overrides the file.
		{"Movies/Unrelated (1999)/Other.Film.mkv", "Other Film", 0},
		{"Downloads/Some.Folder.2020/Movie.Name.2019.mkv", "Movie Name", 2019},
	}
	for _, c := range cases {
		p := ParseFilename(c.path, 0)
		if p.Kind != KindMovie || p.Title != c.title || p.Year != c.year {
			t.Errorf("%s: got kind=%s title=%q year=%d, want movie %q (%d)", c.path, p.Kind, p.Title, p.Year, c.title, c.year)
		}
	}
}

func TestCycle59MultiEpisodeAndSpecials(t *testing.T) {
	cases := []struct {
		path              string
		title             string
		season, ep, epEnd int
	}{
		{"Show.S01E01E02.1080p.mkv", "Show", 1, 1, 2},
		{"Show.S01E01-E03.1080p.mkv", "Show", 1, 1, 3},
		{"Show.S01E01-02.1080p.mkv", "Show", 1, 1, 2},
		{"Show.S01E01-E02-E03.mkv", "Show", 1, 1, 3},
		{"Show.s01e01-e02.mkv", "Show", 1, 1, 2},
		{"Show - S01E01-E02 - Title.mkv", "Show", 1, 1, 2},
		{"Show.S01E09-E10.mkv", "Show", 1, 9, 10},
		{"Show.S00E01.mkv", "Show", 0, 1, 0},
		{"TV/Show/Season 00/Show - S00E01 - Special.mkv", "Show", 0, 1, 0},
		{"TV/Show (2010)/Specials/Show.S00E05.mkv", "Show", 0, 5, 0},
		{"1923.S01E01.1080p.mkv", "1923", 1, 1, 0},
		{"24.S01E01.mkv", "24", 1, 1, 0},
		{"9-1-1.S01E01.mkv", "9-1-1", 1, 1, 0},
	}
	for _, c := range cases {
		p := ParseFilename(c.path, 0)
		if p.Kind != KindEpisode || p.Title != c.title || p.Season != c.season || p.Episode != c.ep || p.EpisodeEnd != c.epEnd {
			t.Errorf("%s: got kind=%s title=%q S%dE%d-%d, want %q S%dE%d-%d", c.path, p.Kind, p.Title, p.Season, p.Episode, p.EpisodeEnd, c.title, c.season, c.ep, c.epEnd)
		}
	}
}

func openCycle59DB(t *testing.T) *db.Manager {
	t.Helper()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	return dbm
}

func writeMedia(t *testing.T, root, rel string) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte("0123456789"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCycle59ImportMultiEpisodeAndSpecials(t *testing.T) {
	dbm := openCycle59DB(t)
	root := t.TempDir()
	ctx := context.Background()
	multi := "TV/Show/Season 01/Show.S01E01E02.1080p.mkv"
	special := "TV/Show/Season 00/Show.S00E01.mkv"
	writeMedia(t, root, multi)
	writeMedia(t, root, special)

	// Client sends season/episode but omits episode_end (as a hand-built API call might).
	res, err := Import(ctx, dbm, nil, root, []ImportItem{
		{RelPath: multi, Kind: KindEpisode, Title: "Show", Season: 1, Episode: 1},
		{RelPath: special, Kind: KindEpisode, Title: "Show"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Imported != 2 || len(res.Errors) != 0 {
		t.Fatalf("unexpected import result: %+v", res)
	}
	var titles int
	_ = dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM titles WHERE media_type = 'tv'").Scan(&titles)
	if titles != 1 {
		t.Fatalf("multi-episode + special must share one series row, got %d", titles)
	}
	rows, err := dbm.Main.QueryContext(ctx, "SELECT season_number, episode_number, file_path FROM episodes ORDER BY season_number, episode_number")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[[2]int]string{}
	for rows.Next() {
		var s, e int
		var fp string
		_ = rows.Scan(&s, &e, &fp)
		got[[2]int{s, e}] = fp
	}
	if got[[2]int{1, 1}] != multi || got[[2]int{1, 2}] != multi {
		t.Fatalf("S01E01E02 must mark both episodes, got %+v", got)
	}
	if got[[2]int{0, 1}] != special {
		t.Fatalf("S00E01 special must stay in season 0, got %+v", got)
	}
}

func TestCycle59YearlessFileMergesWithExistingTitle(t *testing.T) {
	dbm := openCycle59DB(t)
	root := t.TempDir()
	ctx := context.Background()
	if _, err := dbm.Main.ExecContext(ctx,
		"INSERT INTO titles (media_type, title, year, overview, poster_url, monitored, created_at, updated_at) VALUES ('movie', '300', 2006, '', '', 1, 'x', 'x')"); err != nil {
		t.Fatal(err)
	}
	rel := "Movies/300 (2006)/300.mkv"
	writeMedia(t, root, rel)
	if _, err := Import(ctx, dbm, nil, root, []ImportItem{{RelPath: rel, Kind: KindMovie}}); err != nil {
		t.Fatal(err)
	}
	var n int
	_ = dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM titles WHERE media_type = 'movie'").Scan(&n)
	if n != 1 {
		t.Fatalf("yearless 300.mkv inside '300 (2006)' must merge into the existing title, got %d titles", n)
	}
}

func TestCycle59CaseInsensitivePathDedup(t *testing.T) {
	orig := caseInsensitiveFS
	t.Cleanup(func() { caseInsensitiveFS = orig })
	dbm := openCycle59DB(t)
	ctx := context.Background()
	if _, err := dbm.Main.ExecContext(ctx,
		"INSERT INTO titles (id, media_type, title, year, overview, poster_url, monitored, created_at, updated_at) VALUES (7, 'movie', 'Dune', 2021, '', '', 1, 'x', 'x')"); err != nil {
		t.Fatal(err)
	}
	if _, err := dbm.Main.ExecContext(ctx,
		"INSERT INTO slots (title_id, label, profile, edition, status, file_path, created_at, updated_at) VALUES (7, 'A', '1080p-direct', 'Standard', 'available', 'Movies/Dune (2021)/Dune.mkv', 'x', 'x')"); err != nil {
		t.Fatal(err)
	}
	recased := "movies/dune (2021)/DUNE.mkv"

	for _, ci := range []bool{true, false} {
		caseInsensitiveFS = ci
		existing := QueryExistingPaths(ctx, dbm)
		if got := existing[PathKey(recased)]; got != ci {
			t.Fatalf("caseInsensitive=%v: re-cased path already-imported=%v", ci, got)
		}
		if !existing[PathKey("/Movies/Dune (2021)/Dune.mkv")] {
			t.Fatalf("caseInsensitive=%v: exact path (leading slash) must match", ci)
		}
		var owned bool
		_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
			_, owned = findOwnerByPath(ctx, tx, recased, RootTarget{})
			return nil
		})
		if owned != ci {
			t.Fatalf("caseInsensitive=%v: findOwnerByPath(re-cased)=%v", ci, owned)
		}
	}
}
