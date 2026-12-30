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

type stubTMDBSearcher struct {
	tmdbResults []indexers.SearchResult
	textResults []indexers.SearchResult
	tmdbCalls   int
	textCalls   int
}

func (s *stubTMDBSearcher) SearchMovieByTMDB(ctx context.Context, tmdbID int64, profileID string) ([]indexers.SearchResult, []decision.DecisionVerdict, error) {
	s.tmdbCalls++
	return s.tmdbResults, nil, nil
}

func (s *stubTMDBSearcher) SearchAllCats(ctx context.Context, query string, cats []int, profileID string) ([]indexers.SearchResult, []decision.DecisionVerdict, error) {
	s.textCalls++
	return s.textResults, nil, nil
}

func TestSearchMoviePrefersTMDBAndFallsBackToText(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	movSvc := movies.NewService(dbm)
	tvSvc := tv.NewService(dbm)
	dlSvc := downloads.NewService(dbm)

	m, err := movSvc.AddMovie(context.Background(), movies.AddMovieInput{
		TMDBID: 693134,
		Title:  "Dune: Part Two",
		Year:   2024,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Case 1: TMDB search returns a matching release -> text search is skipped.
	s1 := &stubTMDBSearcher{
		tmdbResults: []indexers.SearchResult{{
			IndexerID: 1, IndexerName: "Geek", Protocol: "usenet",
			Title:  "Dune.Part.Two.2024.1080p.WEB-DL.DDP5.1.H.264-GRP",
			Link:   nzbLink("example.invalid/nzb/1"),
			SizeGB: 5.2,
		}},
	}
	h1 := NewService(dbm, s1, dlSvc, movSvc, tvSvc, nil)
	out1, err := h1.SearchMovie(context.Background(), m.ID, 0)
	if err != nil {
		t.Fatalf("SearchMovie TMDB hit error: %v", err)
	}
	if s1.tmdbCalls != 1 || s1.textCalls != 0 {
		t.Fatalf("expected 1 TMDB call & 0 text calls, got tmdb=%d text=%d", s1.tmdbCalls, s1.textCalls)
	}
	if len(out1.Candidates) != 1 {
		t.Fatalf("expected 1 candidate, got %d", len(out1.Candidates))
	}

	// Case 2: TMDB search returns nothing -> seamlessly falls back to title+year text search.
	s2 := &stubTMDBSearcher{
		textResults: []indexers.SearchResult{{
			IndexerID: 1, IndexerName: "Geek", Protocol: "usenet",
			Title:  "Dune.Part.Two.2024.1080p.BluRay.x264-GRP",
			Link:   nzbLink("example.invalid/nzb/2"),
			SizeGB: 8.1,
		}},
	}
	h2 := NewService(dbm, s2, dlSvc, movSvc, tvSvc, nil)
	out2, err := h2.SearchMovie(context.Background(), m.ID, 0)
	if err != nil {
		t.Fatalf("SearchMovie fallback error: %v", err)
	}
	if s2.tmdbCalls != 1 || s2.textCalls == 0 {
		t.Fatalf("expected TMDB attempt + text fallback, got tmdb=%d text=%d", s2.tmdbCalls, s2.textCalls)
	}
	if len(out2.Candidates) != 1 {
		t.Fatalf("expected 1 fallback candidate, got %d", len(out2.Candidates))
	}
}
