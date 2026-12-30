package importer

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/tv"
)

func TestSeasonPackThatMatchesNothingSaysWhichFilesAndWhy(t *testing.T) {
	e := newImportEnv(t)
	ctx := context.Background()
	ser, err := e.tvs.AddSeries(ctx, tv.AddSeriesInput{Title: "Elephants Dream", Year: 2006, InitialSeasons: 1, EpsPerSeason: 2})
	if err != nil {
		t.Fatal(err)
	}
	tid := ser.ID
	rel := "Elephants.Dream.S01.Complete.1080p.WEB-DL-GRP"
	d, _ := e.dl.CreateDownloadForTarget(ctx, downloads.DownloadTarget{TitleID: &tid}, rel, "usenet")
	pd := filepath.Join(e.stage, rel)
	_ = os.MkdirAll(pd, 0o755)
	_ = os.WriteFile(filepath.Join(pd, "a8f3e9c1b2d4e6f7a8b9c0d1e2f3a4b5.mkv"), make([]byte, 9000), 0o644)
	_ = os.WriteFile(filepath.Join(pd, "Elephants.Dream.S03E07.1080p.WEB-DL-GRP.mkv"), make([]byte, 8000), 0o644)

	res, err := e.imp.ImportOne(ctx, d.ID, pd)
	if err == nil || res.Status != "failed" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	for _, want := range []string{"a8f3e9c1b2d4e6f7a8b9c0d1e2f3a4b5.mkv", "no episode number", "S03E07", "not an episode of this show"} {
		if !strings.Contains(res.Reason, want) {
			t.Fatalf("reason %q does not mention %q", res.Reason, want)
		}
	}
	got, _ := e.dl.GetDownload(ctx, d.ID)
	if !strings.Contains(got.LastError, "a8f3e9c1b2d4e6f7a8b9c0d1e2f3a4b5.mkv") {
		t.Fatalf("download error %q should name the file", got.LastError)
	}
}
