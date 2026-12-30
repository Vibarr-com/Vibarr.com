package importer

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/tv"
)

func TestSeasonPackKeepsTheLargerCopyOfAnEpisodeInTwoFileTypes(t *testing.T) {
	e := newImportEnv(t)
	ctx := context.Background()
	ser, err := e.tvs.AddSeries(ctx, tv.AddSeriesInput{Title: "Caminandes", Year: 2017, InitialSeasons: 1, EpsPerSeason: 2})
	if err != nil {
		t.Fatal(err)
	}
	tid := ser.ID
	rel := "Caminandes.S01.1080p.WEB-DL-GRP"
	d, _ := e.dl.CreateDownloadForTarget(ctx, downloads.DownloadTarget{TitleID: &tid}, rel, "usenet")
	pd := filepath.Join(e.stage, rel)
	_ = os.MkdirAll(pd, 0o755)
	_ = os.WriteFile(filepath.Join(pd, "Caminandes.S01E01.1080p.WEB-DL-GRP.mkv"), make([]byte, 9000), 0o644)
	_ = os.WriteFile(filepath.Join(pd, "Caminandes.S01E01.720p.WEB-DL-GRP.mp4"), make([]byte, 3000), 0o644)
	_ = os.WriteFile(filepath.Join(pd, "Caminandes.S01E02.1080p.WEB-DL-GRP.mkv"), make([]byte, 8000), 0o644)

	res, err := e.imp.ImportOne(ctx, d.ID, pd)
	if err != nil || res.Status != "imported" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	var fp string
	var size int64
	_ = e.dbm.Main.QueryRowContext(ctx, "SELECT file_path, file_size_bytes FROM episodes WHERE title_id = ? AND season_number = 1 AND episode_number = 1", ser.ID).Scan(&fp, &size)
	if fp != "TV/Caminandes/Season 01/Caminandes - S01E01.mkv" || size != 9000 {
		t.Fatalf("episode 1 records %q (%d bytes), want the larger mkv", fp, size)
	}
	if _, err := os.Stat(filepath.Join(e.media, filepath.FromSlash(fp))); err != nil {
		t.Fatalf("recorded episode file is missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(e.media, "TV", "Caminandes", "Season 01", "Caminandes - S01E01.mp4")); !os.IsNotExist(err) {
		t.Fatalf("the smaller second copy must not be placed in the library (err=%v)", err)
	}
	if res.LeftBehind != 1 {
		t.Fatalf("left behind = %d, want 1", res.LeftBehind)
	}
}
