package hunt

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/movies"
)

// Releases of short films are often posted without the year. When the title+year query only finds
// releases that cannot be used, the plain title query must still run so a usable release is found.
func TestMovieSearchTriesPlainTitleWhenYearQueryHasNothingUsable(t *testing.T) {
	fs := &fakeSearcher{byQuery: map[string][]indexers.SearchResult{
		"Big Buck Bunny 2008": {
			{IndexerID: 1, IndexerName: "Idx", Protocol: "newznab", Title: "Big.Buck.Bunny.2008.1080p.x264-60fps", SizeGB: 0.45, Link: nzbLink("idx/1")},
		},
		"Big Buck Bunny": {
			{IndexerID: 1, IndexerName: "Idx", Protocol: "newznab", Title: "Big.Buck.Bunny.2008.1080p.x264-60fps", SizeGB: 0.45, Link: nzbLink("idx/1")},
			{IndexerID: 1, IndexerName: "Idx", Protocol: "newznab", Title: "big buck bunny 720p h264", SizeGB: 0.2, Link: nzbLink("idx/2")},
		},
	}}
	dbm, mov, _, _, h := newTestEnv(t, fs)
	ctx := context.Background()
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			"INSERT INTO release_blocklist (release_title, indexer_name, media_type, reason, created_at) VALUES (?, 'Idx', 'movie', 'failed', ?)",
			"Big.Buck.Bunny.2008.1080p.x264-60fps", time.Now().UTC().Format(time.RFC3339))
		return err
	}); err != nil {
		t.Fatalf("insert blocklist: %v", err)
	}
	m, err := mov.AddMovie(ctx, movies.AddMovieInput{Title: "Big Buck Bunny", Year: 2008, Slots: []movies.SlotInput{{Label: "Best", Profile: "any"}}})
	if err != nil {
		t.Fatalf("AddMovie: %v", err)
	}

	out, err := h.SearchMovie(ctx, m.ID, m.Slots[0].ID)
	if err != nil {
		t.Fatalf("SearchMovie: %v", err)
	}
	if out.Accepted != 1 || out.Blocklisted != 1 {
		t.Fatalf("accepted=%d blocklisted=%d after queries %v, want the release without a year found by the plain title query", out.Accepted, out.Blocklisted, fs.queries)
	}
	if len(fs.queries) != 2 {
		t.Fatalf("queries %v, want the year query then the plain title query", fs.queries)
	}
}

func TestMovieSearchStopsAfterYearQueryWhenItFindsAUsableRelease(t *testing.T) {
	fs := &fakeSearcher{byQuery: map[string][]indexers.SearchResult{
		"Sintel 2010": {
			{IndexerID: 1, IndexerName: "Idx", Protocol: "newznab", Title: "Sintel.2010.1080p.WEB.H264-GRP", SizeGB: 0.6, Link: nzbLink("idx/1")},
		},
	}}
	_, mov, _, _, h := newTestEnv(t, fs)
	ctx := context.Background()
	m, err := mov.AddMovie(ctx, movies.AddMovieInput{Title: "Sintel", Year: 2010, Slots: []movies.SlotInput{{Label: "Best", Profile: "any"}}})
	if err != nil {
		t.Fatalf("AddMovie: %v", err)
	}
	out, err := h.SearchMovie(ctx, m.ID, m.Slots[0].ID)
	if err != nil {
		t.Fatalf("SearchMovie: %v", err)
	}
	if out.Accepted != 1 || len(fs.queries) != 1 {
		t.Fatalf("accepted=%d queries=%v, want one query and one usable release", out.Accepted, fs.queries)
	}
}
