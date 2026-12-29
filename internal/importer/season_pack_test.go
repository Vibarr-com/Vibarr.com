package importer

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
)

func TestPickVideosSettlingAndUnpackGuards(t *testing.T) {
	now := time.Now().UTC()
	old := now.Add(-5 * time.Minute)

	// 1. Stable video alongside a .part file must return StillSettlingError
	dir1 := t.TempDir()
	vid1 := filepath.Join(dir1, "Movie.2024.1080p.mkv")
	part1 := filepath.Join(dir1, "Movie.2024.1080p.mkv.part")
	_ = os.WriteFile(vid1, make([]byte, 2048), 0o644)
	_ = os.WriteFile(part1, make([]byte, 512), 0o644)
	_ = os.Chtimes(vid1, old, old)
	_ = os.Chtimes(part1, now.Add(-5*time.Second), now.Add(-5*time.Second))

	if _, err := PickVideos(dir1, Options{StableFor: 60 * time.Second, Now: func() time.Time { return now }}); err == nil {
		t.Fatal("expected StillSettlingError when .part file is present")
	} else {
		var se *StillSettlingError
		if !errors.As(err, &se) {
			t.Fatalf("expected StillSettlingError, got %v", err)
		}
	}

	// 2. _UNPACK_ folder blocks import as StillSettlingError
	dir2 := t.TempDir()
	unpackDir := filepath.Join(dir2, "_UNPACK_Movie.2024")
	_ = os.MkdirAll(unpackDir, 0o755)
	vid2 := filepath.Join(dir2, "Movie.2024.1080p.mkv")
	_ = os.WriteFile(vid2, make([]byte, 4096), 0o644)
	_ = os.Chtimes(vid2, old, old)
	if _, err := PickVideos(dir2, Options{StableFor: 60 * time.Second, Now: func() time.Time { return now }}); err == nil {
		t.Fatal("expected StillSettlingError when _UNPACK_ dir exists")
	}

	// 3. Settling main video next to smaller stable clip blocks entire import (never grabs smaller clip!)
	dir3 := t.TempDir()
	smallStable := filepath.Join(dir3, "Clip.2024.1080p.mkv")
	bigSettling := filepath.Join(dir3, "Main.2024.2160p.mkv")
	_ = os.WriteFile(smallStable, make([]byte, 1024), 0o644)
	_ = os.WriteFile(bigSettling, make([]byte, 8192), 0o644)
	_ = os.Chtimes(smallStable, old, old)
	_ = os.Chtimes(bigSettling, now.Add(-5*time.Second), now.Add(-5*time.Second))
	if _, err := PickVideos(dir3, Options{StableFor: 60 * time.Second, Now: func() time.Time { return now }}); err == nil {
		t.Fatal("expected StillSettlingError when any playable video is still settling")
	}
}

func TestSubtitleNormalizationAndNestedSubs(t *testing.T) {
	cases := map[string]string{
		"2_English":          "en",
		"3_Eng_Forced":       "en.forced",
		"4_English_SDH":      "en.sdh",
		"es.forced":          "es.forced",
		"Spanish_CC":         "es.sdh",
		"Japanese":           "ja",
		"German.Default.SDH": "de.default.sdh",
	}
	for raw, want := range cases {
		if got := normalizeSubtitleTag(raw); got != want {
			t.Errorf("normalizeSubtitleTag(%q) = %q, want %q", raw, got, want)
		}
	}

	// Nested Subs/<VideoStem>/2_English.srt + 3_Eng_Forced.srt imported as Plex/Jellyfin .en.srt & .en.forced.srt
	root := t.TempDir()
	srcDir := filepath.Join(root, "staging", "Movie.2024")
	mediaDir := filepath.Join(root, "media")
	nestedSubs := filepath.Join(srcDir, "Subs", "Movie.2024.1080p")
	_ = os.MkdirAll(nestedSubs, 0o755)
	_ = os.MkdirAll(filepath.Join(mediaDir, "Movies", "Movie (2024)"), 0o755)

	vidPath := filepath.Join(srcDir, "Movie.2024.1080p.mkv")
	_ = os.WriteFile(vidPath, []byte("video"), 0o644)
	_ = os.WriteFile(filepath.Join(nestedSubs, "2_English.srt"), []byte("1\n00:00:01,000 --> 00:00:02,000\nHi\n"), 0o644)
	_ = os.WriteFile(filepath.Join(nestedSubs, "3_Eng_Forced.srt"), []byte("1\n00:00:01,000 --> 00:00:02,000\nSign\n"), 0o644)

	dstAbs := filepath.Join(mediaDir, "Movies", "Movie (2024)", "Movie (2024).mkv")
	n := importSidecarSubtitles(context.Background(), mediaDir, vidPath, dstAbs, false)
	if n != 2 {
		t.Fatalf("expected 2 normalized nested subtitles imported, got %d", n)
	}
	for _, wantFile := range []string{"Movie (2024).en.srt", "Movie (2024).en.forced.srt"} {
		if _, err := os.Stat(filepath.Join(mediaDir, "Movies", "Movie (2024)", wantFile)); err != nil {
			t.Fatalf("expected subtitle %s to exist: %v", wantFile, err)
		}
	}
}

func TestWindowsDrivePathMapCaseInsensitive(t *testing.T) {
	maps := []PathMap{{Remote: `D:\Downloads\Complete`, Local: "/mnt/staging"}}
	got := ApplyPathMaps(`d:/downloads/complete/Movie.2024/movie.mkv`, maps)
	want := filepath.Join("/mnt/staging", "Movie.2024", "movie.mkv")
	if got != want {
		t.Fatalf("ApplyPathMaps case-insensitive Windows drive failed: got %q, want %q", got, want)
	}
}

func TestSeasonPackMultiEpisodeImport(t *testing.T) {
	dir := t.TempDir()
	stageDir := filepath.Join(dir, "staging")
	mediaDir := filepath.Join(dir, "media")
	packDir := filepath.Join(stageDir, "Severance.S01.1080p.WEB-DL")
	_ = os.MkdirAll(filepath.Join(packDir, "Sample"), 0o755)
	_ = os.MkdirAll(mediaDir, 0o755)

	// 3 real episodes + 1 sample (sample must be skipped)
	for _, ep := range []string{"Severance.S01E01.1080p.WEB-DL.mkv", "Severance.S01E02.1080p.WEB-DL.mkv", "Severance.S01E03.1080p.WEB-DL.mkv"} {
		_ = os.WriteFile(filepath.Join(packDir, ep), make([]byte, 4096), 0o644)
	}
	_ = os.WriteFile(filepath.Join(packDir, "Sample", "sample.mkv"), make([]byte, 1024), 0o644)
	// Episode-specific subtitle next to S01E02 only
	_ = os.WriteFile(filepath.Join(packDir, "Severance.S01E02.en.forced.srt"), []byte("1\n00:00:01,000 --> 00:00:02,000\nSub\n"), 0o644)

	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	var titleID int64
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx,
			"INSERT INTO titles (media_type, title, year, created_at, updated_at) VALUES ('tv', 'Severance', 2022, ?, ?) RETURNING id",
			now, now,
		).Scan(&titleID); err != nil {
			return err
		}
		for epNum := 1; epNum <= 3; epNum++ {
			if _, err := tx.ExecContext(ctx,
				"INSERT INTO episodes (title_id, season_number, episode_number, name, status, created_at, updated_at) VALUES (?, 1, ?, '', 'missing', ?, ?)",
				titleID, epNum, now, now,
			); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed series: %v", err)
	}

	dlSvc := downloads.NewService(dbm)
	dl, err := dlSvc.CreateDownload(ctx, "Severance.S01.1080p.WEB-DL", "torrent")
	if err != nil {
		t.Fatalf("CreateDownload: %v", err)
	}
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, "UPDATE downloads SET title_id = ? WHERE id = ?", titleID, dl.ID)
		return e
	})

	imp := New(dbm, dlSvc, nil, Config{
		StagingDir: func(context.Context) string { return stageDir },
		MediaDir:   func(context.Context) string { return mediaDir },
	}, Options{StableFor: 0})

	res, err := imp.ImportOne(ctx, dl.ID, packDir)
	if err != nil {
		t.Fatalf("ImportOne season pack failed: %v", err)
	}
	if res.Status != "imported" || res.SubtitlesImported != 1 {
		t.Fatalf("unexpected season pack result: %+v", res)
	}

	// Verify all 3 episodes are now available in DB and on disk
	var availCount int
	_ = dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM episodes WHERE title_id = ? AND status = 'available'", titleID).Scan(&availCount)
	if availCount != 3 {
		t.Fatalf("expected 3 available episodes after season pack import, got %d", availCount)
	}
	// Verify S01E02 subtitle exists with normalized .en.forced.srt name (and NOT copied onto S01E01!)
	ep2Sub := filepath.Join(mediaDir, "TV", "Severance", "Season 01", "Severance - S01E02.en.forced.srt")
	if _, err := os.Stat(ep2Sub); err != nil {
		t.Fatalf("expected S01E02 subtitle at %s: %v", ep2Sub, err)
	}
	ep1Sub := filepath.Join(mediaDir, "TV", "Severance", "Season 01", "Severance - S01E01.en.forced.srt")
	if _, err := os.Stat(ep1Sub); err == nil {
		t.Fatalf("S01E02 subtitle must NOT be mis-attached to S01E01!")
	}
}
