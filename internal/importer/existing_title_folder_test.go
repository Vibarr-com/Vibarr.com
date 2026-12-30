package importer

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/tv"
)

type importEnv struct {
	dir, stage, media string
	dbm               *db.Manager
	dl                *downloads.Service
	mov               *movies.Service
	tvs               *tv.Service
	imp               *Service
}

func newImportEnv(t *testing.T) *importEnv {
	dir := t.TempDir()
	e := &importEnv{dir: dir, stage: filepath.Join(dir, "staging"), media: filepath.Join(dir, "media")}
	_ = os.MkdirAll(e.stage, 0o755)
	_ = os.MkdirAll(e.media, 0o755)
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dbm.Close() })
	e.dbm = dbm
	e.dl = downloads.NewService(dbm)
	e.mov = movies.NewService(dbm)
	e.tvs = tv.NewService(dbm)
	e.imp = New(dbm, e.dl, nil, Config{
		StagingDir: func(context.Context) string { return e.stage },
		MediaDir:   func(context.Context) string { return e.media },
	}, Options{StableFor: 0})
	return e
}

func writeLibFile(t *testing.T, media, rel string, data []byte) {
	t.Helper()
	abs := filepath.Join(media, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestNewEpisodeGoesIntoTheShowsExistingFolders(t *testing.T) {
	e := newImportEnv(t)
	ctx := context.Background()
	ser, err := e.tvs.AddSeries(ctx, tv.AddSeriesInput{Title: "Severance", Year: 2022, InitialSeasons: 2, EpsPerSeason: 3})
	if err != nil {
		t.Fatal(err)
	}
	// A library that was scanned in keeps its own layout.
	existing := "TV Shows/Severance (2022)/S1/Severance.S01E01.1080p.mkv"
	writeLibFile(t, e.media, existing, []byte("old-episode-one"))
	_ = e.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE episodes SET status = 'available', file_path = ? WHERE title_id = ? AND season_number = 1 AND episode_number = 1", existing, ser.ID)
		return err
	})

	var ep2, ep4 int64
	_ = e.dbm.Main.QueryRowContext(ctx, "SELECT id FROM episodes WHERE title_id = ? AND season_number = 1 AND episode_number = 2", ser.ID).Scan(&ep2)
	_ = e.dbm.Main.QueryRowContext(ctx, "SELECT id FROM episodes WHERE title_id = ? AND season_number = 2 AND episode_number = 1", ser.ID).Scan(&ep4)
	tid := ser.ID

	for _, tc := range []struct {
		epID    int64
		release string
		want    string
	}{
		{ep2, "Severance.S01E02.1080p.WEB-DL-GRP", "TV Shows/Severance (2022)/S1/Severance - S01E02.mkv"},
		{ep4, "Severance.S02E01.1080p.WEB-DL-GRP", "TV Shows/Severance (2022)/Season 02/Severance - S02E01.mkv"},
	} {
		d, err := e.dl.CreateDownloadForTarget(ctx, downloads.DownloadTarget{TitleID: &tid, EpisodeID: tc.epID}, tc.release, "usenet")
		if err != nil {
			t.Fatal(err)
		}
		src := filepath.Join(e.stage, tc.release+".mkv")
		_ = os.WriteFile(src, make([]byte, 4096), 0o644)
		res, err := e.imp.ImportOne(ctx, d.ID, src)
		if err != nil || res.Status != "imported" {
			t.Fatalf("%s: res=%+v err=%v", tc.release, res, err)
		}
		if res.FinalPath != tc.want {
			t.Fatalf("%s imported to %q, want %q", tc.release, res.FinalPath, tc.want)
		}
		if _, err := os.Stat(filepath.Join(e.media, filepath.FromSlash(tc.want))); err != nil {
			t.Fatalf("file not at %s: %v", tc.want, err)
		}
	}
	if _, err := os.Stat(filepath.Join(e.media, filepath.FromSlash(existing))); err != nil {
		t.Fatalf("existing episode file must stay: %v", err)
	}

	pack := "Severance.S02.1080p.WEB-DL-GRP"
	d, _ := e.dl.CreateDownloadForTarget(ctx, downloads.DownloadTarget{TitleID: &tid}, pack, "usenet")
	packDir := filepath.Join(e.stage, pack)
	_ = os.MkdirAll(packDir, 0o755)
	for _, n := range []string{"Severance.S02E02.1080p.WEB-DL-GRP.mkv", "Severance.S02E03.1080p.WEB-DL-GRP.mkv"} {
		_ = os.WriteFile(filepath.Join(packDir, n), make([]byte, 4096), 0o644)
	}
	if res, err := e.imp.ImportOne(ctx, d.ID, packDir); err != nil || res.Status != "imported" {
		t.Fatalf("pack: res=%+v err=%v", res, err)
	}
	for _, rel := range []string{"TV Shows/Severance (2022)/Season 02/Severance - S02E02.mkv", "TV Shows/Severance (2022)/Season 02/Severance - S02E03.mkv"} {
		if _, err := os.Stat(filepath.Join(e.media, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("pack episode not at %s: %v", rel, err)
		}
	}
}

func TestMovieUpgradeStaysInTheMoviesExistingFolder(t *testing.T) {
	e := newImportEnv(t)
	ctx := context.Background()
	m, err := e.mov.AddMovie(ctx, movies.AddMovieInput{Title: "Big Buck Bunny", Year: 2008, Slots: []movies.SlotInput{{Label: "1080p", Profile: "1080p-direct"}}})
	if err != nil {
		t.Fatal(err)
	}
	existing := "Films/Big.Buck.Bunny.2008.720p/Big.Buck.Bunny.2008.720p.mp4"
	writeLibFile(t, e.media, existing, []byte("old-720p"))
	writeLibFile(t, e.media, "Films/Big.Buck.Bunny.2008.720p/poster.jpg", []byte("art"))
	_ = e.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE slots SET status = 'available', file_path = ? WHERE id = ?", existing, m.Slots[0].ID)
		return err
	})
	tid := m.ID
	rel := "Big.Buck.Bunny.2008.1080p.BluRay.x264-GRP"
	d, _ := e.dl.CreateDownloadForTarget(ctx, downloads.DownloadTarget{TitleID: &tid, SlotID: m.Slots[0].ID}, rel, "usenet")
	src := filepath.Join(e.stage, rel+".mkv")
	_ = os.WriteFile(src, make([]byte, 4096), 0o644)
	res, err := e.imp.ImportOne(ctx, d.ID, src)
	if err != nil || res.Status != "imported" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	want := "Films/Big.Buck.Bunny.2008.720p/Big Buck Bunny (2008) - [1080p].mkv"
	if res.FinalPath != want {
		t.Fatalf("upgrade imported to %q, want %q", res.FinalPath, want)
	}
	if _, err := os.Stat(filepath.Join(e.media, "Films", "Big.Buck.Bunny.2008.720p", "poster.jpg")); err != nil {
		t.Fatalf("folder artwork must stay: %v", err)
	}
}

func TestSharedFlatFolderIsNotTakenAsATitleFolder(t *testing.T) {
	e := newImportEnv(t)
	ctx := context.Background()
	add := func(title string, year int) movies.Movie {
		m, err := e.mov.AddMovie(ctx, movies.AddMovieInput{Title: title, Year: year, Slots: []movies.SlotInput{{Label: "1080p", Profile: "1080p-direct"}}})
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	sintel := add("Sintel", 2010)
	tears := add("Tears of Steel", 2012)
	for _, x := range []struct {
		slot int64
		rel  string
	}{{sintel.Slots[0].ID, "Films/Sintel.2010.mkv"}, {tears.Slots[0].ID, "Films/Tears.of.Steel.2012.mkv"}} {
		writeLibFile(t, e.media, x.rel, []byte("old"))
		_ = e.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, "UPDATE slots SET status = 'available', file_path = ? WHERE id = ?", x.rel, x.slot)
			return err
		})
	}
	tid := sintel.ID
	rel := "Sintel.2010.1080p.BluRay-GRP"
	d, _ := e.dl.CreateDownloadForTarget(ctx, downloads.DownloadTarget{TitleID: &tid, SlotID: sintel.Slots[0].ID}, rel, "usenet")
	src := filepath.Join(e.stage, rel+".mkv")
	_ = os.WriteFile(src, make([]byte, 4096), 0o644)
	res, err := e.imp.ImportOne(ctx, d.ID, src)
	if err != nil || res.Status != "imported" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if want := "Movies/Sintel (2010)/Sintel (2010) - [1080p].mkv"; res.FinalPath != want {
		t.Fatalf("imported to %q, want %q", res.FinalPath, want)
	}
}
