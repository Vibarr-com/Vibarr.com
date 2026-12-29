package importer

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/tv"
)

func TestImportEpisodeAndSeasonPackPersistMeasuredQuality(t *testing.T) {
	dir := t.TempDir()
	stageRoot := filepath.Join(dir, "staging")
	mediaRoot := filepath.Join(dir, "media")
	singleDir := filepath.Join(stageRoot, "Severance.S01E01.1080p.WEB-DL.H265-GRP")
	packDir := filepath.Join(stageRoot, "Severance.S02.2160p.WEB-DL.HDR10.HEVC-PACK")
	for _, p := range []string{singleDir, packDir, mediaRoot} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	payload := append([]byte{0x1A, 0x45, 0xDF, 0xA3}, make([]byte, 4096)...)
	// Obfuscated filename inside single episode folder: quality must come from release title.
	if err := os.WriteFile(filepath.Join(singleDir, "a1b2c3d4e5f60718293a4b5c6d7e8f90.mkv"), payload, 0o644); err != nil {
		t.Fatal(err)
	}
	// Season pack files inside pack folder.
	for _, fn := range []string{"Severance.S02E01.mkv", "Severance.S02E02.mkv"} {
		if err := os.WriteFile(filepath.Join(packDir, fn), payload, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	ctx := context.Background()
	tvSvc := tv.NewService(dbm)
	dlSvc := downloads.NewService(dbm)
	sr, err := tvSvc.AddSeries(ctx, tv.AddSeriesInput{
		Title: "Severance", Year: 2022, InitialSeasons: 2, EpsPerSeason: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	var s1e1ID, s2e1ID, s2e2ID int64
	for _, ep := range sr.Episodes {
		switch {
		case ep.SeasonNumber == 1 && ep.EpisodeNumber == 1:
			s1e1ID = ep.ID
		case ep.SeasonNumber == 2 && ep.EpisodeNumber == 1:
			s2e1ID = ep.ID
		case ep.SeasonNumber == 2 && ep.EpisodeNumber == 2:
			s2e2ID = ep.ID
		}
	}

	imp := New(dbm, dlSvc, nil, Config{
		StagingDir: func(context.Context) string { return stageRoot },
		MediaDir:   func(context.Context) string { return mediaRoot },
	}, Options{StableFor: 0})

	// 1. Single obfuscated episode import
	dl1, err := dlSvc.CreateDownloadForTarget(ctx,
		downloads.DownloadTarget{TitleID: &sr.ID, EpisodeID: s1e1ID},
		"Severance.S01E01.1080p.WEB-DL.H265-GRP", "usenet",
	)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = dbm.Main.ExecContext(ctx, "UPDATE downloads SET state = 'completed', staging_path = ? WHERE id = ?", singleDir, dl1.ID)
	if res, err := imp.ImportOne(ctx, dl1.ID, singleDir); err != nil || res.Status != "imported" {
		t.Fatalf("single episode import failed: res=%+v err=%v", res, err)
	}

	// 2. Season pack import (title-level TV download)
	dl2, err := dlSvc.CreateDownloadForTarget(ctx,
		downloads.DownloadTarget{TitleID: &sr.ID},
		"Severance.S02.2160p.WEB-DL.HDR10.HEVC-PACK", "usenet",
	)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = dbm.Main.ExecContext(ctx, "UPDATE downloads SET state = 'completed', staging_path = ? WHERE id = ?", packDir, dl2.ID)
	if res, err := imp.ImportOne(ctx, dl2.ID, packDir); err != nil || res.Status != "imported" {
		t.Fatalf("season pack import failed: res=%+v err=%v", res, err)
	}

	type mqDoc struct {
		Resolution string   `json:"resolution"`
		Source     string   `json:"source"`
		Codec      string   `json:"codec"`
		HDR        []string `json:"hdr"`
	}
	readMQ := func(epID int64) mqDoc {
		var raw string
		if err := dbm.Main.QueryRowContext(ctx, "SELECT measured_quality FROM episodes WHERE id = ?", epID).Scan(&raw); err != nil {
			t.Fatalf("query measured_quality ep %d: %v", epID, err)
		}
		var doc mqDoc
		if err := json.Unmarshal([]byte(raw), &doc); err != nil {
			t.Fatalf("unmarshal measured_quality ep %d (%q): %v", epID, raw, err)
		}
		return doc
	}

	mq1 := readMQ(s1e1ID)
	if mq1.Resolution != "1080p" || mq1.Source != "web-dl" || mq1.Codec != "hevc" {
		t.Fatalf("S01E01 unexpected measured_quality: %+v", mq1)
	}
	for _, id := range []int64{s2e1ID, s2e2ID} {
		mq := readMQ(id)
		if mq.Resolution != "2160p" || mq.Source != "web-dl" || mq.Codec != "hevc" || len(mq.HDR) == 0 {
			t.Fatalf("pack ep %d unexpected measured_quality: %+v", id, mq)
		}
	}
}
