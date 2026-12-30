package importer

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/tv"
)

func stageFile(t *testing.T, e *importEnv, release, name string, data []byte) string {
	t.Helper()
	dir := filepath.Join(e.stage, release)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func blocklisted(t *testing.T, e *importEnv, release string) bool {
	t.Helper()
	var n int
	if err := e.dbm.Main.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM release_blocklist WHERE release_title = ?", release).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n > 0
}

func TestFirstMovieGrabWithAnotherShowInsideIsHeld(t *testing.T) {
	e := newImportEnv(t)
	ctx := context.Background()
	m, err := e.mov.AddMovie(ctx, movies.AddMovieInput{Title: "Sintel", Year: 2010, Slots: []movies.SlotInput{{Label: "1080p", Profile: "1080p-direct"}}})
	if err != nil {
		t.Fatal(err)
	}
	rel := "Sintel.2010.1080p.WEB-DL-GRP"
	d, _ := e.dl.CreateDownloadForTarget(ctx, downloads.DownloadTarget{TitleID: &m.ID, SlotID: m.Slots[0].ID}, rel, "usenet")
	dir := stageFile(t, e, rel, "Other.Show.S02E05.1080p.mkv", make([]byte, 4096))
	res, err := e.imp.ImportOne(ctx, d.ID, dir)
	if !errors.Is(err, ErrUnrelatedMedia) {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if got, _ := e.dl.GetDownload(ctx, d.ID); got.State != "blocked" || !blocklisted(t, e, rel) {
		t.Fatalf("state=%q blocklisted=%v", got.State, blocklisted(t, e, rel))
	}
}

func TestEpisodeGrabWithAnotherEpisodeInsideIsHeld(t *testing.T) {
	cases := []struct {
		release, file string
		held          bool
	}{
		{"Elephants.Dream.S01E01.1080p.WEB-DL-GRP", "Other.Show.S02E05.1080p.mkv", true},
		{"Elephants.Dream.S01E01.1080p.WEB-DL-GRP", "Elephants.Dream.S01E02.1080p.mkv", true},
		{"Elephants.Dream.S01E01.1080p.WEB-DL-GRP", "Elephants.Dream.S01E01.1080p.mkv", false},
		{"Elephants.Dream.S01E01.1080p.WEB-DL-GRP", "Elephants.Dream.S01E01E02.1080p.mkv", false},
		{"Elephants.Dream.S01E01.1080p.WEB-DL-GRP", "a8f3e9c1b2d4e6f7a8b9c0d1e2f3a4b5.mkv", false},
		// The release was picked under another numbering, and the file agrees with it.
		{"Elephants.Dream.S02E05.1080p.WEB-DL-GRP", "Elephants.Dream.S02E05.1080p.mkv", false},
	}
	for _, tc := range cases {
		t.Run(tc.release+"/"+tc.file, func(t *testing.T) {
			e := newImportEnv(t)
			ctx := context.Background()
			ser, err := e.tvs.AddSeries(ctx, tv.AddSeriesInput{Title: "Elephants Dream", Year: 2006, InitialSeasons: 1, EpsPerSeason: 2})
			if err != nil {
				t.Fatal(err)
			}
			d, _ := e.dl.CreateDownloadForTarget(ctx, downloads.DownloadTarget{TitleID: &ser.ID, EpisodeID: ser.Episodes[0].ID}, tc.release, "usenet")
			dir := stageFile(t, e, tc.release, tc.file, make([]byte, 4096))
			res, err := e.imp.ImportOne(ctx, d.ID, dir)
			if errors.Is(err, ErrUnrelatedMedia) != tc.held || blocklisted(t, e, tc.release) != tc.held {
				t.Fatalf("held=%v wanted %v: res=%+v err=%v", !tc.held, tc.held, res, err)
			}
		})
	}
}

func TestVideoFarSmallerThanTheListedReleaseIsHeld(t *testing.T) {
	for listed, held := range map[int64]bool{8 << 30: true, 4096: false, 0: false} {
		e := newImportEnv(t)
		ctx := context.Background()
		m, err := e.mov.AddMovie(ctx, movies.AddMovieInput{Title: "Sintel", Year: 2010, Slots: []movies.SlotInput{{Label: "1080p", Profile: "1080p-direct"}}})
		if err != nil {
			t.Fatal(err)
		}
		rel := "Sintel.2010.1080p.WEB-DL-GRP"
		d, _ := e.dl.CreateDownloadForTarget(ctx, downloads.DownloadTarget{TitleID: &m.ID, SlotID: m.Slots[0].ID}, rel, "usenet")
		if _, err := e.dbm.Main.ExecContext(ctx, "UPDATE downloads SET size_bytes = ? WHERE id = ?", listed, d.ID); err != nil {
			t.Fatal(err)
		}
		dir := stageFile(t, e, rel, "Sintel.2010.1080p.mkv", make([]byte, 4096))
		if res, err := e.imp.ImportOne(ctx, d.ID, dir); errors.Is(err, ErrUnrelatedMedia) != held {
			t.Fatalf("listed %d: res=%+v err=%v", listed, res, err)
		}
	}
}
