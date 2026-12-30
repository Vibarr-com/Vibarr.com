package importer

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/tv"
)

func TestSeasonPackSafeAtomicUpgradeAndCrossExtensionCleanup(t *testing.T) {
	dir := t.TempDir()
	stageDir := filepath.Join(dir, "staging")
	mediaDir := filepath.Join(dir, "media")
	if err := os.MkdirAll(stageDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		t.Fatal(err)
	}

	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	tvSvc := tv.NewService(dbm)
	dl := downloads.NewService(dbm)
	imp := New(dbm, dl, nil, Config{
		StagingDir: func(context.Context) string { return stageDir },
		MediaDir:   func(context.Context) string { return mediaDir },
	}, Options{StableFor: 0})

	ctx := context.Background()
	ser, err := tvSvc.AddSeries(ctx, tv.AddSeriesInput{
		Title:          "Andor",
		Year:           2022,
		InitialSeasons: 1,
		EpsPerSeason:   3,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Pre-populate library:
	// - E01: owned .mkv (same-extension PROPER/4K upgrade -> MUST atomically replace)
	// - E02: owned .mp4 (cross-extension upgrade to .mkv -> MUST remove obsolete .mp4)
	// - E03: UNOWNED .mkv sitting on disk while DB has file_path='' -> MUST NOT be clobbered!
	ep1Rel := "TV/Andor/Season 01/Andor - S01E01.mkv"
	ep2OldRel := "TV/Andor/Season 01/Andor - S01E02.mp4"
	ep3UnownedRel := "TV/Andor/Season 01/Andor - S01E03.mkv"
	seasonDir := filepath.Join(mediaDir, "TV", "Andor", "Season 01")
	if err := os.MkdirAll(seasonDir, 0o755); err != nil {
		t.Fatal(err)
	}
	old1Bytes := bytes.Repeat([]byte("A"), 2048)
	old2Bytes := bytes.Repeat([]byte("B"), 2048)
	unowned3Bytes := bytes.Repeat([]byte("U"), 2048)
	if err := os.WriteFile(filepath.Join(mediaDir, filepath.FromSlash(ep1Rel)), old1Bytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mediaDir, filepath.FromSlash(ep2OldRel)), old2Bytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mediaDir, filepath.FromSlash(ep3UnownedRel)), unowned3Bytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE episodes SET status = 'available', file_path = ?, file_size_bytes = ?, measured_quality = '{"resolution":"1080p","source":"web-dl"}' WHERE id = ?`, ep1Rel, len(old1Bytes), ser.Episodes[0].ID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE episodes SET status = 'available', file_path = ?, file_size_bytes = ?, measured_quality = '{"resolution":"1080p","source":"web-dl"}' WHERE id = ?`, ep2OldRel, len(old2Bytes), ser.Episodes[1].ID); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Stage upgraded 4K season pack with all 3 episodes as .mkv.
	packDir := filepath.Join(stageDir, "Andor.S01.2160p.WEB-DL.DV-UPGRADE")
	if err := os.MkdirAll(packDir, 0o755); err != nil {
		t.Fatal(err)
	}
	new1Bytes := bytes.Repeat([]byte("1"), 4096)
	new2Bytes := bytes.Repeat([]byte("2"), 4096)
	new3Bytes := bytes.Repeat([]byte("3"), 4096)
	for name, body := range map[string][]byte{
		"Andor.S01E01.2160p.WEB-DL.mkv": new1Bytes,
		"Andor.S01E02.2160p.WEB-DL.mkv": new2Bytes,
		"Andor.S01E03.2160p.WEB-DL.mkv": new3Bytes,
	} {
		if err := os.WriteFile(filepath.Join(packDir, name), body, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	item, err := dl.CreateDownload(ctx, "Andor.S01.2160p.WEB-DL.DV-UPGRADE", "usenet")
	if err != nil {
		t.Fatal(err)
	}
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE downloads SET title_id = ?, episode_id = ? WHERE id = ?", ser.ID, ser.Episodes[0].ID, item.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	res, err := imp.ImportOne(ctx, item.ID, packDir)
	if err != nil || res.Status != "imported" {
		t.Fatalf("ImportOne upgrade season pack failed: res=%+v err=%v", res, err)
	}

	// E01 must have been atomically replaced with new 4K bytes.
	got1, err := os.ReadFile(filepath.Join(mediaDir, filepath.FromSlash(ep1Rel)))
	if err != nil {
		t.Fatalf("read E01: %v", err)
	}
	if !bytes.Equal(got1, new1Bytes) {
		t.Fatalf("E01 was not replaced with upgraded payload (len=%d)", len(got1))
	}

	// E02 must have new .mkv and obsolete .mp4 must be cleaned up.
	ep2NewRel := "TV/Andor/Season 01/Andor - S01E02.mkv"
	got2, err := os.ReadFile(filepath.Join(mediaDir, filepath.FromSlash(ep2NewRel)))
	if err != nil {
		t.Fatalf("read E02 .mkv: %v", err)
	}
	if !bytes.Equal(got2, new2Bytes) {
		t.Fatalf("E02 .mkv content mismatch")
	}
	if _, err := os.Stat(filepath.Join(mediaDir, filepath.FromSlash(ep2OldRel))); !os.IsNotExist(err) {
		t.Fatalf("obsolete E02 .mp4 should have been cleaned up, stat err=%v", err)
	}

	// E03 unowned file MUST NOT have been clobbered!
	got3, err := os.ReadFile(filepath.Join(mediaDir, filepath.FromSlash(ep3UnownedRel)))
	if err != nil {
		t.Fatalf("read E03: %v", err)
	}
	if !bytes.Equal(got3, unowned3Bytes) {
		t.Fatalf("unowned E03 file on disk was clobbered!")
	}
}

func TestSeasonPackDailyEpisodesAndSceneCanonicalNaming(t *testing.T) {
	dir := t.TempDir()
	stageDir := filepath.Join(dir, "staging")
	mediaDir := filepath.Join(dir, "media")
	if err := os.MkdirAll(stageDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		t.Fatal(err)
	}

	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	tvSvc := tv.NewService(dbm)
	dl := downloads.NewService(dbm)
	imp := New(dbm, dl, nil, Config{
		StagingDir: func(context.Context) string { return stageDir },
		MediaDir:   func(context.Context) string { return mediaDir },
	}, Options{StableFor: 0})

	ctx := context.Background()

	// 1. Multi-episode daily-show pack with per-date sidecar subtitles (no cross-episode contamination).
	dailySer, err := tvSvc.AddSeries(ctx, tv.AddSeriesInput{
		Title:          "The Daily Show",
		Year:           1996,
		InitialSeasons: 1,
		EpsPerSeason:   2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE episodes SET air_date = '2026-12-10' WHERE id = ?", dailySer.Episodes[0].ID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "UPDATE episodes SET air_date = '2026-12-11' WHERE id = ?", dailySer.Episodes[1].ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	dailyPack := filepath.Join(stageDir, "The.Daily.Show.2026.Week50.1080p")
	if err := os.MkdirAll(filepath.Join(dailyPack, "Subs"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string][]byte{
		"The.Daily.Show.2026.12.10.1080p.WEB-DL.mkv":  make([]byte, 3072),
		"The.Daily.Show.2026.12.11.1080p.WEB-DL.mkv":  make([]byte, 3072),
		"Subs/The.Daily.Show.2026.12.10.1080p.en.srt": []byte("1\n00:00:01,000 --> 00:00:02,000\nDec 10\n"),
		"Subs/The.Daily.Show.2026.12.11.1080p.en.srt": []byte("1\n00:00:01,000 --> 00:00:02,000\nDec 11\n"),
	} {
		if err := os.WriteFile(filepath.Join(dailyPack, filepath.FromSlash(name)), body, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	dailyDL, err := dl.CreateDownload(ctx, "The.Daily.Show.2026.Week50.1080p", "usenet")
	if err != nil {
		t.Fatal(err)
	}
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE downloads SET title_id = ?, episode_id = ? WHERE id = ?", dailySer.ID, dailySer.Episodes[0].ID, dailyDL.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	res, err := imp.ImportOne(ctx, dailyDL.ID, dailyPack)
	if err != nil || res.Status != "imported" {
		t.Fatalf("daily pack ImportOne failed: res=%+v err=%v", res, err)
	}
	sub1, err := os.ReadFile(filepath.Join(mediaDir, "TV", "The Daily Show", "Season 01", "The Daily Show - S01E01.en.srt"))
	if err != nil || !bytes.Contains(sub1, []byte("Dec 10")) {
		t.Fatalf("S01E01 subtitle mismatch: content=%q err=%v", string(sub1), err)
	}
	sub2, err := os.ReadFile(filepath.Join(mediaDir, "TV", "The Daily Show", "Season 01", "The Daily Show - S01E02.en.srt"))
	if err != nil || !bytes.Contains(sub2, []byte("Dec 11")) {
		t.Fatalf("S01E02 subtitle mismatch: content=%q err=%v", string(sub2), err)
	}

	// 2. Scene-mapped season pack must write canonical library filenames (not scene numbers).
	sceneSer, err := tvSvc.AddSeries(ctx, tv.AddSeriesInput{
		Title:          "Anime Show",
		Year:           2024,
		InitialSeasons: 1,
		EpsPerSeason:   2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE episodes SET scene_season = 2, scene_episode = 1 WHERE id = ?", sceneSer.Episodes[0].ID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "UPDATE episodes SET scene_season = 2, scene_episode = 2 WHERE id = ?", sceneSer.Episodes[1].ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	scenePack := filepath.Join(stageDir, "Anime.Show.S02.1080p.WEB-DL")
	if err := os.MkdirAll(scenePack, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, fn := range []string{"Anime.Show.S02E01.1080p.mkv", "Anime.Show.S02E02.1080p.mkv"} {
		if err := os.WriteFile(filepath.Join(scenePack, fn), make([]byte, 3072), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sceneDL, err := dl.CreateDownload(ctx, "Anime.Show.S02.1080p.WEB-DL", "usenet")
	if err != nil {
		t.Fatal(err)
	}
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE downloads SET title_id = ?, episode_id = ? WHERE id = ?", sceneSer.ID, sceneSer.Episodes[0].ID, sceneDL.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	res2, err := imp.ImportOne(ctx, sceneDL.ID, scenePack)
	if err != nil || res2.Status != "imported" {
		t.Fatalf("scene pack ImportOne failed: res=%+v err=%v", res2, err)
	}
	var gotPath string
	if err := dbm.Main.QueryRowContext(ctx, "SELECT file_path FROM episodes WHERE id = ?", sceneSer.Episodes[0].ID).Scan(&gotPath); err != nil {
		t.Fatal(err)
	}
	wantCanon := "TV/Anime Show/Season 01/Anime Show - S01E01.mkv"
	if gotPath != wantCanon {
		t.Fatalf("expected canonical library path %q, got %q", wantCanon, gotPath)
	}
}
