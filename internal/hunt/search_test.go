package hunt

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/decision"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/tv"
)

type fakeSearcher struct {
	queries []string
	cats    [][]int
	byQuery map[string][]indexers.SearchResult
	results []indexers.SearchResult
}

func (f *fakeSearcher) SearchAllCats(_ context.Context, q string, cats []int, _ string) ([]indexers.SearchResult, []decision.DecisionVerdict, error) {
	f.queries = append(f.queries, q)
	f.cats = append(f.cats, cats)
	if f.byQuery != nil {
		return f.byQuery[q], nil, nil
	}
	return f.results, nil, nil
}

func newTestEnv(t *testing.T, s Searcher) (*db.Manager, *movies.Service, *tv.Service, *downloads.Service, *Service) {
	t.Helper()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	mov := movies.NewService(dbm)
	tvSvc := tv.NewService(dbm)
	dl := downloads.NewService(dbm)
	h := NewService(dbm, s, dl, mov, tvSvc, NewStore(15*time.Minute, 500))
	return dbm, mov, tvSvc, dl, h
}

func TestRankPairsVerdictWithResult(t *testing.T) {
	// Intentionally give results in worse-to-better order to verify each candidate gets its OWN verdict.
	fs := &fakeSearcher{
		results: []indexers.SearchResult{
			{IndexerID: 1, IndexerName: "IdxA", Protocol: "newznab", Title: "Dune.2021.CAM.x264-BAD", SizeGB: 1.2, Link: nzbLink("idx/1")},
			{IndexerID: 1, IndexerName: "IdxA", Protocol: "newznab", Title: "Dune.2021.720p.WEB-DL.x264-MID", SizeGB: 3.0, Link: nzbLink("idx/2")},
			{IndexerID: 2, IndexerName: "IdxB", Protocol: "torznab", Title: "Dune.2021.1080p.WEB-DL.H265.HEVC-BEST", SizeGB: 5.5, Link: torrentLink("idx/3")},
		},
	}
	_, mov, _, _, h := newTestEnv(t, fs)
	ctx := context.Background()
	m, err := mov.AddMovie(ctx, movies.AddMovieInput{
		Title: "Dune",
		Year:  2021,
		Slots: []movies.SlotInput{{Label: "1080p", Profile: "1080p-direct"}},
	})
	if err != nil {
		t.Fatalf("AddMovie: %v", err)
	}

	out, err := h.SearchMovie(ctx, m.ID, m.Slots[0].ID)
	if err != nil {
		t.Fatalf("SearchMovie: %v", err)
	}
	if len(out.Candidates) != 3 {
		t.Fatalf("expected 3 candidates, got %d", len(out.Candidates))
	}
	prof, _ := decision.FindProfile("1080p-direct")
	for _, c := range out.Candidates {
		want := decision.Evaluate(decision.Parse(c.ReleaseTitle, c.SizeGB), prof)
		if c.Score != want.Score || c.Accepted != want.Accepted {
			t.Fatalf("mismatched verdict for %q: got score=%d accepted=%v, want score=%d accepted=%v",
				c.ReleaseTitle, c.Score, c.Accepted, want.Score, want.Accepted)
		}
	}
	if out.Candidates[0].ReleaseTitle != "Dune.2021.1080p.WEB-DL.H265.HEVC-BEST" {
		t.Fatalf("expected best release ranked first, got %q", out.Candidates[0].ReleaseTitle)
	}
}

func TestBlocklistFiltersAcrossMediaType(t *testing.T) {
	fs := &fakeSearcher{
		results: []indexers.SearchResult{
			{IndexerID: 1, IndexerName: "Idx", Protocol: "torznab", Title: "Severance.S01E02.1080p.WEB-DL.HEVC-GRP", SizeGB: 1.5, Link: torrentLink("idx/1")},
		},
	}
	dbm, _, tvSvc, _, h := newTestEnv(t, fs)
	ctx := context.Background()
	// Swaparr writes media_type='movie' even for TV releases (F12); blocklist match must ignore media_type.
	err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			"INSERT INTO release_blocklist (release_title, indexer_name, media_type, reason, created_at) VALUES (?, 'Idx', 'movie', 'stalled', ?)",
			"Severance.S01E02.1080p.WEB-DL.HEVC-GRP", time.Now().UTC().Format(time.RFC3339),
		)
		return err
	})
	if err != nil {
		t.Fatalf("insert blocklist: %v", err)
	}

	sr, err := tvSvc.AddSeries(ctx, tv.AddSeriesInput{Title: "Severance", Year: 2022, InitialSeasons: 1, EpsPerSeason: 3})
	if err != nil {
		t.Fatalf("AddSeries: %v", err)
	}
	out, err := h.SearchEpisode(ctx, sr.ID, sr.Episodes[1].ID, "1080p-direct")
	if err != nil {
		t.Fatalf("SearchEpisode: %v", err)
	}
	if len(out.Candidates) != 1 || !out.Candidates[0].Blocklisted || out.Candidates[0].Accepted {
		t.Fatalf("expected candidate marked blocklisted and not accepted, got %+v", out.Candidates)
	}
	if out.Blocklisted != 1 || out.Accepted != 0 {
		t.Fatalf("unexpected counts: %+v", out)
	}
}

func TestEpisodeQueryCanonicalAndFallbacks(t *testing.T) {
	fs := &fakeSearcher{
		byQuery: map[string][]indexers.SearchResult{
			"Attack on Titan 05": {
				{IndexerID: 1, IndexerName: "Nyaa", Protocol: "torznab", Title: "Attack.on.Titan.05.1080p.WEB-DL.HEVC", SizeGB: 1.1, Link: torrentLink("idx/5")},
			},
		},
	}
	dbm, _, tvSvc, _, h := newTestEnv(t, fs)
	ctx := context.Background()
	sr, err := tvSvc.AddSeries(ctx, tv.AddSeriesInput{Title: "Attack on Titan", Year: 2013, InitialSeasons: 1, EpsPerSeason: 5})
	if err != nil {
		t.Fatalf("AddSeries: %v", err)
	}
	ep := sr.Episodes[4] // S01E05, abs 5
	// Give distinct scene numbering to trigger all 3 query fallbacks.
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE episodes SET scene_season = 2, scene_episode = 1 WHERE id = ?", ep.ID)
		return err
	})

	out, err := h.SearchEpisode(ctx, sr.ID, ep.ID, "1080p-direct")
	if err != nil {
		t.Fatalf("SearchEpisode: %v", err)
	}
	wantQueries := []string{"Attack on Titan S01E05", "Attack on Titan S02E01", "Attack on Titan 05"}
	if len(out.QueriesTried) != len(wantQueries) {
		t.Fatalf("queries tried=%v want=%v", out.QueriesTried, wantQueries)
	}
	for i, w := range wantQueries {
		if out.QueriesTried[i] != w {
			t.Fatalf("query[%d]=%q want %q", i, out.QueriesTried[i], w)
		}
	}
	if len(out.Candidates) != 1 {
		t.Fatalf("expected 1 fallback candidate, got %d", len(out.Candidates))
	}
}

func TestUnknownProtocolDroppedAndDeduped(t *testing.T) {
	fs := &fakeSearcher{
		results: []indexers.SearchResult{
			{IndexerID: 1, IndexerName: "IdxA", Protocol: "gopher", Title: "Bad.Proto.1080p.WEB-DL", SizeGB: 4.0},
			{IndexerID: 1, IndexerName: "IdxA", Protocol: "newznab", Title: "Dune.2021.1080p.WEB-DL.HEVC", SizeGB: 4.0},
			{IndexerID: 1, IndexerName: "IdxA", Protocol: "newznab", Title: "dune.2021.1080p.web-dl.hevc", SizeGB: 4.0},
			{IndexerID: 2, IndexerName: "IdxB", Protocol: "torznab", Title: "Dune.2021.1080p.WEB-DL.HEVC", SizeGB: 4.0},
		},
	}
	_, mov, _, _, h := newTestEnv(t, fs)
	ctx := context.Background()
	m, _ := mov.AddMovie(ctx, movies.AddMovieInput{Title: "Dune", Year: 2021})
	out, err := h.SearchMovie(ctx, m.ID, 0)
	if err != nil {
		t.Fatalf("SearchMovie: %v", err)
	}
	if len(out.Candidates) != 2 {
		t.Fatalf("expected unknown protocol dropped + same-indexer dupe removed -> 2 candidates, got %d", len(out.Candidates))
	}
}
