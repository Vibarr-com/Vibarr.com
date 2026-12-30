package cleanup_test

import (
	"context"
	"database/sql"
	"testing"
	"time"
)

func seedDupEpisode(t *testing.T, dbtx interface {
	WriteMain(context.Context, func(*sql.Tx) error) error
}, tmdbID int, title string, season, episode int, rel, ts string) {
	t.Helper()
	ctx := context.Background()
	if err := dbtx.WriteMain(ctx, func(tx *sql.Tx) error {
		var id int64
		if err := tx.QueryRowContext(ctx,
			"INSERT INTO titles (media_type, tmdb_id, title, year, created_at, updated_at) VALUES ('tv', ?, ?, 2020, ?, ?) RETURNING id",
			tmdbID, title, ts, ts).Scan(&id); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx,
			"INSERT INTO episodes (title_id, season_number, episode_number, status, file_path, file_size_bytes, created_at, updated_at) VALUES (?, ?, ?, 'available', ?, 100, ?, ?)",
			id, season, episode, rel, ts, ts)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAuditDuplicatesDoesNotPairAnotherShowInSharedFolder(t *testing.T) {
	dbm, _, svc, mainDir, _, fixedNow := setupDuplicateTestEnv(t)
	old := fixedNow.Add(-72 * time.Hour)
	ts := old.Format(time.RFC3339Nano)

	writeAgedVideo(t, mainDir, "tv/anime/Alpha Show/Alpha.Show.S01E01.1080p.mkv", 3000, old)
	writeAgedVideo(t, mainDir, "tv/anime/Beta Show/Beta.Show.S01E01.1080p.mkv", 3100, old)
	writeAgedVideo(t, mainDir, "flat/Gamma.Show.S01E01.1080p.mkv", 3200, old)
	writeAgedVideo(t, mainDir, "flat/Delta.Show.S01E01.1080p.mkv", 3300, old)
	writeAgedVideo(t, mainDir, "flat/Epsilon.Show.S01E01.1080p.mkv", 3400, old)
	seedDupEpisode(t, dbm, 501, "Alpha Show", 1, 1, "tv/anime/Alpha Show/Alpha.Show.S01E01.1080p.mkv", ts)
	seedDupEpisode(t, dbm, 502, "Gamma Show", 1, 1, "flat/Gamma.Show.S01E01.1080p.mkv", ts)
	seedDupEpisode(t, dbm, 503, "Delta Show", 1, 1, "flat/Delta.Show.S01E01.1080p.mkv", ts)

	rep, err := svc.AuditDuplicates(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	orphans := 0
	for _, g := range rep.Groups {
		if g.Category != "orphan" {
			paths := []string{}
			for _, f := range g.Files {
				paths = append(paths, f.RelPath)
			}
			t.Errorf("files of different shows grouped as %s of %q: %v", g.Category, g.TitleName, paths)
			continue
		}
		orphans++
	}
	if orphans != 2 {
		t.Errorf("orphans = %d, want 2 (Beta Show and Epsilon Show)", orphans)
	}
}
