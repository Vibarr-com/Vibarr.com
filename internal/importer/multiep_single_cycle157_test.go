package importer

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/tv"
)

func TestCycle157SingleFileMultiEpisodeImportAndUpgrade(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	dbm, err := db.Open(filepath.Join(tmp, "main.db"), filepath.Join(tmp, "logs.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	stagingDir := filepath.Join(tmp, "staging")
	mediaDir := filepath.Join(tmp, "media")
	_ = os.MkdirAll(stagingDir, 0o755)
	_ = os.MkdirAll(mediaDir, 0o755)

	tvSvc := tv.NewService(dbm)
	series, err := tvSvc.AddSeries(ctx, tv.AddSeriesInput{
		Title: "Severance", Year: 2022, InitialSeasons: 1, EpsPerSeason: 5,
	})
	if err != nil {
		t.Fatalf("AddSeries: %v", err)
	}
	var epIDs [6]int64
	for _, ep := range series.Episodes {
		if ep.SeasonNumber == 1 && ep.EpisodeNumber >= 1 && ep.EpisodeNumber <= 5 {
			epIDs[ep.EpisodeNumber] = ep.ID
		}
	}

	dlSvc := downloads.NewService(dbm)
	impSvc := New(dbm, dlSvc, nil, Config{
		MediaDir:   func(context.Context) string { return mediaDir },
		StagingDir: func(context.Context) string { return stagingDir },
	}, Options{StableFor: 0})

	readEps := func() map[int]struct{ status, path string } {
		t.Helper()
		rows, qerr := dbm.Main.QueryContext(ctx, "SELECT episode_number, status, file_path FROM episodes WHERE title_id = ?", series.ID)
		if qerr != nil {
			t.Fatalf("query episodes: %v", qerr)
		}
		defer rows.Close()
		out := map[int]struct{ status, path string }{}
		for rows.Next() {
			var num int
			var st, fp string
			if err := rows.Scan(&num, &st, &fp); err != nil {
				t.Fatalf("scan: %v", err)
			}
			out[num] = struct{ status, path string }{st, fp}
		}
		return out
	}

	// 1. Single-file 2-part premiere (S01E01E02.mp4) grabbed via Episode 1 marks BOTH Ep 1 and Ep 2 available!
	rel1Dir := filepath.Join(stagingDir, "Severance.S01E01E02.1080p")
	_ = os.MkdirAll(rel1Dir, 0o755)
	mp4Path := filepath.Join(rel1Dir, "Severance.S01E01E02.1080p.WEB-DL.mp4")
	_ = os.WriteFile(mp4Path, make([]byte, 8192), 0o644)
	oldTime := time.Now().Add(-5 * time.Minute)
	_ = os.Chtimes(mp4Path, oldTime, oldTime)

	dl1, err := dlSvc.CreateDownloadForTarget(ctx, downloads.DownloadTarget{
		TitleID: &series.ID, EpisodeID: epIDs[1],
	}, "Severance.S01E01E02.1080p.WEB-DL", "usenet")
	if err != nil {
		t.Fatalf("CreateDownload 1: %v", err)
	}
	res1, err := impSvc.ImportOne(ctx, dl1.ID, rel1Dir)
	if err != nil {
		t.Fatalf("ImportOne S01E01E02 failed: %v", err)
	}
	wantMP4 := "TV/Severance/Season 01/Severance - S01E01-E02.mp4"
	if res1.FinalPath != wantMP4 {
		t.Fatalf("FinalPath = %q, want %q", res1.FinalPath, wantMP4)
	}

	eps1 := readEps()
	for num := 1; num <= 5; num++ {
		if num == 1 || num == 2 {
			if eps1[num].status != "available" || eps1[num].path != wantMP4 {
				t.Fatalf("Ep %d not marked available with multi-ep path: %+v", num, eps1[num])
			}
		} else if eps1[num].status != "missing" {
			t.Fatalf("Ep %d should still be missing, got %+v", num, eps1[num])
		}
	}

	// 2. Cross-extension upgrade (.mp4 -> .mkv) of the 2-part premiere replaces cleanly and removes old .mp4.
	rel1UpDir := filepath.Join(stagingDir, "Severance.S01E01E02.2160p")
	_ = os.MkdirAll(rel1UpDir, 0o755)
	mkvPath := filepath.Join(rel1UpDir, "Severance.S01E01-E02.2160p.WEB-DL.mkv")
	_ = os.WriteFile(mkvPath, make([]byte, 16384), 0o644)
	_ = os.Chtimes(mkvPath, oldTime, oldTime)

	dl1Up, err := dlSvc.CreateDownloadForTarget(ctx, downloads.DownloadTarget{
		TitleID: &series.ID, EpisodeID: epIDs[1],
	}, "Severance.S01E01-E02.2160p.WEB-DL", "usenet")
	if err != nil {
		t.Fatalf("CreateDownload upgrade: %v", err)
	}
	resUp, err := impSvc.ImportOne(ctx, dl1Up.ID, rel1UpDir)
	if err != nil {
		t.Fatalf("ImportOne upgrade failed: %v", err)
	}
	wantMKV := "TV/Severance/Season 01/Severance - S01E01-E02.mkv"
	if resUp.FinalPath != wantMKV {
		t.Fatalf("upgrade FinalPath = %q, want %q", resUp.FinalPath, wantMKV)
	}
	if _, err := os.Stat(filepath.Join(mediaDir, wantMP4)); !os.IsNotExist(err) {
		t.Fatalf("expected obsolete multi-ep .mp4 to be removed after .mkv upgrade")
	}

	// 3. Obfuscated Usenet filename recovers multi-episode span from item.ReleaseTitle (S01E03-E04).
	relObfDir := filepath.Join(stagingDir, "obf-s01e03e04")
	_ = os.MkdirAll(relObfDir, 0o755)
	obfPath := filepath.Join(relObfDir, "a1b2c3d4e5f6a7b8c9d0e1f2a3b4c5d6.mkv")
	_ = os.WriteFile(obfPath, make([]byte, 8192), 0o644)
	_ = os.Chtimes(obfPath, oldTime, oldTime)

	dlObf, err := dlSvc.CreateDownloadForTarget(ctx, downloads.DownloadTarget{
		TitleID: &series.ID, EpisodeID: epIDs[3],
	}, "Severance.S01E03-E04.1080p.WEB-DL", "usenet")
	if err != nil {
		t.Fatalf("CreateDownload obf: %v", err)
	}
	resObf, err := impSvc.ImportOne(ctx, dlObf.ID, relObfDir)
	if err != nil {
		t.Fatalf("ImportOne obf failed: %v", err)
	}
	wantObf := "TV/Severance/Season 01/Severance - S01E03-E04.mkv"
	if resObf.FinalPath != wantObf {
		t.Fatalf("obf FinalPath = %q, want %q", resObf.FinalPath, wantObf)
	}

	eps2 := readEps()
	for _, num := range []int{3, 4} {
		if eps2[num].status != "available" || eps2[num].path != wantObf {
			t.Fatalf("Ep %d not marked available for obfuscated multi-ep: %+v", num, eps2[num])
		}
	}
	if eps2[5].status != "missing" {
		t.Fatalf("Ep 5 should remain missing, got %+v", eps2[5])
	}
}
