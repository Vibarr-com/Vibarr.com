package importer

import (
	"context"
	"errors"
	"testing"

	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/tv"
)

func htmlPage(size int) []byte {
	return append([]byte("<!DOCTYPE html><html><body>gone</body></html>"), make([]byte, size)...)
}

func TestBrokenMainVideoIsNotReplacedByASmallerOne(t *testing.T) {
	cases := []struct {
		name       string
		broken     []byte
		brokenName string
		good       string
		corrupt    bool
	}{
		{"broken video is the largest", htmlPage(9000), "Sintel.2010.1080p.mkv", "Making.Of.mkv", true},
		{"broken video is empty but is the one named like the release", nil, "Sintel.2010.1080p.mkv", "Making.Of.mkv", true},
		{"broken video is a small extra", htmlPage(100), "Making.Of.mkv", "Sintel.2010.1080p.mkv", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newImportEnv(t)
			ctx := context.Background()
			m, err := e.mov.AddMovie(ctx, movies.AddMovieInput{Title: "Sintel", Year: 2010, Slots: []movies.SlotInput{{Label: "1080p", Profile: "1080p-direct"}}})
			if err != nil {
				t.Fatal(err)
			}
			rel := "Sintel.2010.1080p.WEB-DL-GRP"
			d, _ := e.dl.CreateDownloadForTarget(ctx, downloads.DownloadTarget{TitleID: &m.ID, SlotID: m.Slots[0].ID}, rel, "usenet")
			stageFile(t, e, rel, tc.brokenName, tc.broken)
			dir := stageFile(t, e, rel, tc.good, make([]byte, 4096))
			res, err := e.imp.ImportOne(ctx, d.ID, dir)
			if errors.Is(err, ErrCorruptMedia) != tc.corrupt || (res.Status == "imported") == tc.corrupt {
				t.Fatalf("res=%+v err=%v", res, err)
			}
			if blocklisted(t, e, rel) != tc.corrupt {
				t.Fatalf("blocklisted = %v", !tc.corrupt)
			}
		})
	}
}

func TestSeasonPackCountsABrokenEpisodeAsLeftBehind(t *testing.T) {
	for _, good := range []int{1, 2} {
		e := newImportEnv(t)
		ctx := context.Background()
		ser, err := e.tvs.AddSeries(ctx, tv.AddSeriesInput{Title: "Elephants Dream", Year: 2006, InitialSeasons: 1, EpsPerSeason: 3})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.dbm.Main.ExecContext(ctx, "UPDATE episodes SET status = 'grabbed' WHERE title_id = ?", ser.ID); err != nil {
			t.Fatal(err)
		}
		rel := "Elephants.Dream.S01.1080p.WEB-DL-GRP"
		d, _ := e.dl.CreateDownloadForTarget(ctx, downloads.DownloadTarget{TitleID: &ser.ID}, rel, "usenet")
		dir := stageFile(t, e, rel, "Elephants.Dream.S01E03.1080p.mkv", htmlPage(9000))
		for _, name := range []string{"Elephants.Dream.S01E01.1080p.mkv", "Elephants.Dream.S01E02.1080p.mkv"}[:good] {
			stageFile(t, e, rel, name, make([]byte, 4096))
		}
		res, err := e.imp.ImportOne(ctx, d.ID, dir)
		if err != nil || res.Status != "imported" || res.LeftBehind != 1 {
			t.Fatalf("%d good: res=%+v err=%v", good, res, err)
		}
		var st string
		if err := e.dbm.Main.QueryRowContext(ctx, "SELECT status FROM episodes WHERE title_id = ? AND episode_number = 3", ser.ID).Scan(&st); err != nil || st != "missing" {
			t.Fatalf("broken episode is %q, want missing (err=%v)", st, err)
		}
		got, _ := e.dl.GetDownload(ctx, d.ID)
		if got.LastError != downloads.PartialImportMarker(1) || !blocklisted(t, e, rel) {
			t.Fatalf("last_error=%q blocklisted=%v", got.LastError, blocklisted(t, e, rel))
		}
	}
}
