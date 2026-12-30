package hunt

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/decision"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/tv"
)

type seasonFallbackStub struct {
	tmdbByKey map[[2]int][]indexers.SearchResult // [season, episode]
	textByQ   map[string][]indexers.SearchResult
	tmdbCalls [][2]int
	textCalls []string
}

func (s *seasonFallbackStub) SearchTVByTMDB(_ context.Context, _ int64, season, episode int, _ string) ([]indexers.SearchResult, []decision.DecisionVerdict, error) {
	s.tmdbCalls = append(s.tmdbCalls, [2]int{season, episode})
	return s.tmdbByKey[[2]int{season, episode}], nil, nil
}

func (s *seasonFallbackStub) SearchAllCats(_ context.Context, query string, _ []int, _ string) ([]indexers.SearchResult, []decision.DecisionVerdict, error) {
	s.textCalls = append(s.textCalls, query)
	return s.textByQ[query], nil, nil
}

func TestSearchEpisodeSeasonPackTMDBFallbackFiltersUnrelatedEpisodes(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	movSvc := movies.NewService(dbm)
	tvSvc := tv.NewService(dbm)
	dlSvc := downloads.NewService(dbm)

	ser, err := tvSvc.AddSeries(context.Background(), tv.AddSeriesInput{
		TMDBID:         1396,
		Title:          "Breaking Bad",
		Year:           2008,
		InitialSeasons: 1,
		EpsPerSeason:   3,
	})
	if err != nil {
		t.Fatal(err)
	}

	stub := &seasonFallbackStub{
		tmdbByKey: map[[2]int][]indexers.SearchResult{
			// Single-episode query returns nothing; whole-season query (ep=0) returns unrelated
			// S01E02/S01E03 plus the complete S01 BluRay season pack.
			{1, 0}: {
				{IndexerID: 1, IndexerName: "Geek", Protocol: "usenet", Title: "Breaking.Bad.S01E02.1080p.BluRay.x264-GRP", Link: nzbLink("example.invalid/e2"), SizeGB: 2.0},
				{IndexerID: 1, IndexerName: "Geek", Protocol: "usenet", Title: "Breaking.Bad.S01E03.1080p.BluRay.x264-GRP", Link: nzbLink("example.invalid/e3"), SizeGB: 2.0},
				{IndexerID: 1, IndexerName: "Geek", Protocol: "usenet", Title: "Breaking.Bad.S01.1080p.BluRay.x264-PACK", Link: nzbLink("example.invalid/s1"), SizeGB: 14.0},
			},
		},
	}
	h := NewService(dbm, stub, dlSvc, movSvc, tvSvc, nil)
	out, err := h.SearchEpisode(context.Background(), ser.ID, ser.Episodes[0].ID, "1080p-direct")
	if err != nil {
		t.Fatalf("SearchEpisode error: %v", err)
	}
	if len(stub.tmdbCalls) != 2 || stub.tmdbCalls[0] != [2]int{1, 1} || stub.tmdbCalls[1] != [2]int{1, 0} {
		t.Fatalf("expected TMDB calls [1,1] then [1,0], got %v", stub.tmdbCalls)
	}
	if len(out.Candidates) != 1 {
		t.Fatalf("expected only matching season pack (unrelated episodes filtered), got %d: %+v", len(out.Candidates), out.Candidates)
	}
	if !out.Candidates[0].IsPack || !out.Candidates[0].Accepted {
		t.Fatalf("expected accepted season pack candidate, got %+v", out.Candidates[0])
	}
}

func TestSearchEpisodeSeasonPackTextFallbackAndSpecialsGuard(t *testing.T) {
	ctx := context.Background()
	fs := &fakeSearcher{
		byQuery: map[string][]indexers.SearchResult{
			"The Wire S01": {
				{IndexerID: 1, IndexerName: "NzbIdx", Protocol: "newznab", Title: "The.Wire.S01E04.1080p.BluRay.x264-GRP", Link: nzbLink("example.invalid/e4"), SizeGB: 2.0},
				{IndexerID: 1, IndexerName: "NzbIdx", Protocol: "newznab", Title: "The.Wire.S01.1080p.BluRay.x264-PACK", Link: nzbLink("example.invalid/pack"), SizeGB: 18.0},
			},
		},
	}
	dbm, _, tvSvc, _, h := newTestEnv(t, fs)
	ser, err := tvSvc.AddSeries(ctx, tv.AddSeriesInput{
		Title:          "The Wire",
		Year:           2002,
		InitialSeasons: 1,
		EpsPerSeason:   2,
	})
	if err != nil {
		t.Fatal(err)
	}

	out, err := h.SearchEpisode(ctx, ser.ID, ser.Episodes[0].ID, "1080p-direct")
	if err != nil {
		t.Fatalf("SearchEpisode text season fallback error: %v", err)
	}
	if len(out.Candidates) != 1 || !out.Candidates[0].IsPack || !out.Candidates[0].Accepted {
		t.Fatalf("expected 1 accepted text season pack, got %+v", out.Candidates)
	}

	// Specials (season 0) must NOT run S00 season-pack fallback.
	var specialID int64
	err = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx,
			`INSERT INTO episodes (title_id, season_number, episode_number, scene_season, scene_episode, absolute_number, name, status, created_at, updated_at)
			 VALUES (?, 0, 1, 0, 0, 0, 'Special 1', 'missing', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z') RETURNING id`,
			ser.ID,
		).Scan(&specialID)
	})
	if err != nil {
		t.Fatal(err)
	}
	fs.queries = nil
	if _, err := h.SearchEpisode(ctx, ser.ID, specialID, "1080p-direct"); err != nil {
		t.Fatalf("SearchEpisode special error: %v", err)
	}
	for _, q := range fs.queries {
		if q == "The Wire S00" {
			t.Fatalf("specials should not trigger S00 season-pack fallback, got queries %v", fs.queries)
		}
	}
}
