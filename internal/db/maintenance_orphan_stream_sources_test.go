package db

import (
	"context"
	"testing"
	"time"
)

// Saved stream sources of a title or episode that was deleted are removed; sources of titles and
// episodes still in the library are kept.
func TestMaintainRemovesStreamSourcesOfDeletedTitlesAndEpisodes(t *testing.T) {
	m := openMaintenanceTestDB(t)
	ctx := context.Background()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	stamp := now.Format(time.RFC3339)

	insertID := func(q string, args ...any) int64 {
		t.Helper()
		var id int64
		if err := m.Main.QueryRowContext(ctx, q+" RETURNING id", args...).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	title := func(mediaType, name string) int64 {
		return insertID("INSERT INTO titles (media_type, title, created_at, updated_at) VALUES (?, ?, ?, ?)", mediaType, name, stamp, stamp)
	}
	source := func(mediaType string, titleID, episodeID int64, release string) {
		insertID(`INSERT INTO stream_sources (media_type, title_id, episode_id, protocol, release_title, created_at, updated_at)
			VALUES (?, ?, ?, 'usenet', ?, ?, ?)`, mediaType, titleID, episodeID, release, stamp, stamp)
	}

	movie := title("movie", "Kept Movie")
	deletedMovie := title("movie", "Deleted Movie")
	show := title("tv", "Kept Show")
	episode := insertID("INSERT INTO episodes (title_id, season_number, episode_number, created_at, updated_at) VALUES (?, 1, 1, ?, ?)", show, stamp, stamp)
	deletedEpisode := insertID("INSERT INTO episodes (title_id, season_number, episode_number, created_at, updated_at) VALUES (?, 1, 2, ?, ?)", show, stamp, stamp)

	source("movie", movie, 0, "kept-movie")
	source("movie", deletedMovie, 0, "deleted-movie")
	source("tv", show, episode, "kept-episode")
	source("tv", show, deletedEpisode, "deleted-episode")
	source("tv", show, 0, "kept-show-level")

	for _, q := range []string{"DELETE FROM titles WHERE id = ?", "DELETE FROM episodes WHERE id = ?"} {
		id := deletedMovie
		if q == "DELETE FROM episodes WHERE id = ?" {
			id = deletedEpisode
		}
		if _, err := m.Main.ExecContext(ctx, q, id); err != nil {
			t.Fatal(err)
		}
	}

	rep := m.Maintain(ctx, now)

	if got := countRows(t, m, "SELECT COUNT(*) FROM stream_sources"); got != 3 || rep.OrphanStreamSourcesPruned != 2 {
		t.Errorf("stream_sources rows = %d (pruned %d), want 3 left", got, rep.OrphanStreamSourcesPruned)
	}
	if countRows(t, m, "SELECT COUNT(*) FROM stream_sources WHERE release_title LIKE 'kept-%'") != 3 {
		t.Error("a source of a title or episode still in the library was removed")
	}
}
