package importer

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/tv"
)

func writeSmallFiles(t *testing.T, dir, prefix string, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%s%05d.nfo", prefix, i)), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPackWithThousandsOfSmallFilesImportsEveryEpisode(t *testing.T) {
	e := newImportEnv(t)
	ctx := context.Background()
	ser, err := e.tvs.AddSeries(ctx, tv.AddSeriesInput{Title: "Andor", Year: 2022, InitialSeasons: 1, EpsPerSeason: 3})
	if err != nil {
		t.Fatal(err)
	}
	pack := "Andor.S01.1080p.WEB-DL-GRP"
	dir := filepath.Join(e.stage, pack)
	deep := filepath.Join(dir, "a", "b", "c", "d", "e")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	for i, p := range []string{filepath.Join(dir, "Andor.S01E01.1080p.mkv"), filepath.Join(deep, "Andor.S01E02.1080p.mkv"), filepath.Join(dir, "Andor.S01E03.1080p.mkv")} {
		if err := os.WriteFile(p, make([]byte, 4096+i), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// These sort between the first and the last episode.
	writeSmallFiles(t, dir, "Andor.S01E02.x", 5000)

	id := ser.ID
	d, err := e.dl.CreateDownloadForTarget(ctx, downloads.DownloadTarget{TitleID: &id}, pack, "usenet")
	if err != nil {
		t.Fatal(err)
	}
	res, err := e.imp.ImportOne(ctx, d.ID, dir)
	if err != nil || res.Status != "imported" || res.LeftBehind != 0 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	for _, ep := range ser.Episodes {
		var status string
		if err := e.dbm.Main.QueryRowContext(ctx, "SELECT status FROM episodes WHERE id = ?", ep.ID).Scan(&status); err != nil {
			t.Fatal(err)
		}
		if status != "available" {
			t.Errorf("S01E%02d is %q after the import, want available", ep.EpisodeNumber, status)
		}
	}
}

func TestDownloadThatCannotBeScannedToTheEndIsNotImported(t *testing.T) {
	t.Run("too many files", func(t *testing.T) {
		old := maxScanEntries
		maxScanEntries = 50
		defer func() { maxScanEntries = old }()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "Andor.S01E01.mkv"), make([]byte, 4096), 0o644); err != nil {
			t.Fatal(err)
		}
		writeSmallFiles(t, dir, "x", 60)
		if v, err := PickVideos(dir, Options{}); err == nil || !strings.Contains(err.Error(), "50 entries") {
			t.Fatalf("videos=%v err=%v, want an error naming the limit", v, err)
		}
	})
	t.Run("folders too deep", func(t *testing.T) {
		dir := t.TempDir()
		deep := filepath.Join(dir, strings.Repeat("d"+string(os.PathSeparator), maxScanDepth+1))
		if err := os.MkdirAll(deep, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "Andor.S01E01.mkv"), make([]byte, 4096), 0o644); err != nil {
			t.Fatal(err)
		}
		if v, err := PickVideos(dir, Options{}); err == nil || !strings.Contains(err.Error(), "folders deep") {
			t.Fatalf("videos=%v err=%v, want an error about the folder depth", v, err)
		}
	})
}
