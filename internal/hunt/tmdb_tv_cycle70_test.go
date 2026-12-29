package hunt

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/decision"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/tv"
)

type stubTMDBTVSearcher struct {
	tmdbResults []indexers.SearchResult
	textResults []indexers.SearchResult
	tmdbCalls   int
	textCalls   int
}

func (s *stubTMDBTVSearcher) SearchTVByTMDB(ctx context.Context, tmdbID int64, season, episode int, profileID string) ([]indexers.SearchResult, []decision.DecisionVerdict, error) {
	s.tmdbCalls++
	return s.tmdbResults, nil, nil
}

func (s *stubTMDBTVSearcher) SearchAllCats(ctx context.Context, query string, cats []int, profileID string) ([]indexers.SearchResult, []decision.DecisionVerdict, error) {
	s.textCalls++
	return s.textResults, nil, nil
}

func TestSearchEpisodePrefersTMDBAndFallsBackToText(t *testing.T) {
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
		TMDBID:         95396,
		Title:          "Severance",
		Year:           2022,
		InitialSeasons: 1,
		EpsPerSeason:   2,
	})
	if err != nil {
		t.Fatal(err)
	}
	epID := ser.Episodes[0].ID

	// Case 1: TMDB TV search returns a matching episode -> text search skipped.
	s1 := &stubTMDBTVSearcher{
		tmdbResults: []indexers.SearchResult{{
			IndexerID: 1, IndexerName: "Geek", Protocol: "usenet",
			Title:  "Severance.S01E01.1080p.WEB-DL.DDP5.1.H.264-GRP",
			Link:   nzbLink("example.invalid/nzb/1"),
			SizeGB: 1.8,
		}},
	}
	h1 := NewService(dbm, s1, dlSvc, movSvc, tvSvc, nil)
	out1, err := h1.SearchEpisode(context.Background(), ser.ID, epID, "1080p-direct")
	if err != nil {
		t.Fatalf("SearchEpisode TMDB hit error: %v", err)
	}
	if s1.tmdbCalls != 1 || s1.textCalls != 0 || len(out1.Candidates) != 1 {
		t.Fatalf("expected 1 TMDB call, 0 text calls, 1 candidate; got tmdb=%d text=%d cand=%d", s1.tmdbCalls, s1.textCalls, len(out1.Candidates))
	}

	// Case 2: TMDB TV search returns nothing -> seamlessly falls back to SxxExx text search.
	s2 := &stubTMDBTVSearcher{
		textResults: []indexers.SearchResult{{
			IndexerID: 1, IndexerName: "Geek", Protocol: "usenet",
			Title:  "Severance.S01E01.1080p.BluRay.x264-GRP",
			Link:   nzbLink("example.invalid/nzb/2"),
			SizeGB: 2.1,
		}},
	}
	h2 := NewService(dbm, s2, dlSvc, movSvc, tvSvc, nil)
	out2, err := h2.SearchEpisode(context.Background(), ser.ID, epID, "1080p-direct")
	if err != nil {
		t.Fatalf("SearchEpisode fallback error: %v", err)
	}
	if s2.tmdbCalls != 1 || s2.textCalls == 0 || len(out2.Candidates) != 1 {
		t.Fatalf("expected TMDB attempt + text fallback + 1 candidate; got tmdb=%d text=%d cand=%d", s2.tmdbCalls, s2.textCalls, len(out2.Candidates))
	}
}
