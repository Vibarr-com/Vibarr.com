package importer

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/tv"
)

func importOneVideo(t *testing.T, e *importEnv, target downloads.DownloadTarget, release string, fill byte) string {
	t.Helper()
	ctx := context.Background()
	d, err := e.dl.CreateDownloadForTarget(ctx, target, release, "usenet")
	if err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(e.stage, release+".mkv")
	if err := os.WriteFile(src, bytes.Repeat([]byte{fill}, 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := e.imp.ImportOne(ctx, d.ID, src)
	if err != nil || res.Status != "imported" {
		t.Fatalf("%s: res=%+v err=%v", release, res, err)
	}
	got, err := os.ReadFile(filepath.Join(e.media, filepath.FromSlash(res.FinalPath)))
	if err != nil || len(got) == 0 || got[0] != fill {
		t.Fatalf("%s: wrong content at %s: %v", release, res.FinalPath, err)
	}
	return res.FinalPath
}

func TestShowsWithTheSameNameGetTheirOwnFolders(t *testing.T) {
	e := newImportEnv(t)
	ctx := context.Background()
	add := func(tmdb int64, year int) tv.Series {
		s, err := e.tvs.AddSeries(ctx, tv.AddSeriesInput{TMDBID: tmdb, Title: "The Office", Year: year, InitialSeasons: 1, EpsPerSeason: 3})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	uk, us, third := add(2996, 2001), add(2316, 2005), add(99001, 2005)
	for _, tc := range []struct {
		show    tv.Series
		ep      int
		release string
		fill    byte
		want    string
	}{
		{uk, 0, "The.Office.UK.S01E01.1080p.WEB-DL-GRP", 'a', "TV/The Office/Season 01/The Office - S01E01.mkv"},
		{us, 0, "The.Office.US.S01E01.1080p.WEB-DL-GRP", 'b', "TV/The Office (2005)/Season 01/The Office - S01E01.mkv"},
		{us, 1, "The.Office.US.S01E02.1080p.WEB-DL-GRP", 'c', "TV/The Office (2005)/Season 01/The Office - S01E02.mkv"},
		{uk, 1, "The.Office.UK.S01E02.1080p.WEB-DL-GRP", 'd', "TV/The Office/Season 01/The Office - S01E02.mkv"},
		{third, 0, "The.Office.IN.S01E01.1080p.WEB-DL-GRP", 'e', "TV/The Office (2005) [tmdbid-99001]/Season 01/The Office - S01E01.mkv"},
	} {
		id := tc.show.ID
		got := importOneVideo(t, e, downloads.DownloadTarget{TitleID: &id, EpisodeID: tc.show.Episodes[tc.ep].ID}, tc.release, tc.fill)
		if got != tc.want {
			t.Errorf("%s imported to %q, want %q", tc.release, got, tc.want)
		}
	}
}

func TestShowsAlreadyMixedInOneFolderStillImport(t *testing.T) {
	e := newImportEnv(t)
	ctx := context.Background()
	uk, err := e.tvs.AddSeries(ctx, tv.AddSeriesInput{TMDBID: 2996, Title: "The Office", Year: 2001, InitialSeasons: 1, EpsPerSeason: 3})
	if err != nil {
		t.Fatal(err)
	}
	us, err := e.tvs.AddSeries(ctx, tv.AddSeriesInput{TMDBID: 2316, Title: "The Office", Year: 2005, InitialSeasons: 1, EpsPerSeason: 3})
	if err != nil {
		t.Fatal(err)
	}
	for rel, ep := range map[string]int64{
		"TV/The Office/Season 01/The Office - S01E01.mkv": uk.Episodes[0].ID,
		"TV/The Office/Season 01/The Office - S01E02.mkv": us.Episodes[1].ID,
	} {
		writeLibFile(t, e.media, rel, []byte("old"))
		if err := e.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, "UPDATE episodes SET status = 'available', file_path = ? WHERE id = ?", rel, ep)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	id := uk.ID
	got := importOneVideo(t, e, downloads.DownloadTarget{TitleID: &id, EpisodeID: uk.Episodes[2].ID}, "The.Office.UK.S01E03.1080p.WEB-DL-GRP", 'a')
	if want := "TV/The Office/Season 01/The Office - S01E03.mkv"; got != want {
		t.Errorf("free name: imported to %q, want %q", got, want)
	}
	got = importOneVideo(t, e, downloads.DownloadTarget{TitleID: &id, EpisodeID: uk.Episodes[1].ID}, "The.Office.UK.S01E02.1080p.WEB-DL-GRP", 'b')
	if want := "TV/The Office (2001)/Season 01/The Office - S01E02.mkv"; got != want {
		t.Errorf("taken name: imported to %q, want %q", got, want)
	}
}

func TestFilmsWithTheSameNameAndYearGetTheirOwnFolders(t *testing.T) {
	e := newImportEnv(t)
	ctx := context.Background()
	for _, tc := range []struct {
		tmdb    int64
		release string
		fill    byte
		want    string
	}{
		{555604, "Pinocchio.2022.1080p.NF.WEB-DL-GRP", 'a', "Movies/Pinocchio (2022)/Pinocchio (2022) - [1080p].mkv"},
		{532639, "Pinocchio.2022.1080p.DSNP.WEB-DL-GRP", 'b', "Movies/Pinocchio (2022) [tmdbid-532639]/Pinocchio (2022) - [1080p].mkv"},
	} {
		m, err := e.mov.AddMovie(ctx, movies.AddMovieInput{TMDBID: tc.tmdb, Title: "Pinocchio", Year: 2022, Slots: []movies.SlotInput{{Label: "1080p", Profile: "1080p-direct"}}})
		if err != nil {
			t.Fatal(err)
		}
		id := m.ID
		got := importOneVideo(t, e, downloads.DownloadTarget{TitleID: &id, SlotID: m.Slots[0].ID}, tc.release, tc.fill)
		if got != tc.want {
			t.Errorf("%s imported to %q, want %q", tc.release, got, tc.want)
		}
	}
}
