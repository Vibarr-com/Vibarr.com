package scanner

import (
	"context"
	"fmt"
	"testing"

	"github.com/vibarr/vibarr/internal/metadata"
)

type stubScannerMatcher struct {
	fn func(ctx context.Context, p Parsed) ([]Match, error)
}

func (s stubScannerMatcher) Match(ctx context.Context, p Parsed) ([]Match, error) {
	return s.fn(ctx, p)
}

func TestEnrichCandidatesSkipsPerFileErrorsAndMarksBudgetPartial(t *testing.T) {
	cands := []Candidate{
		{RelPath: "Movies/BadTag {tmdb-999999999}.mkv", Parsed: Parsed{Kind: KindMovie, Title: "BadTag", TMDBID: 999999999}},
		{RelPath: "Movies/TooLong.mkv", Parsed: Parsed{Kind: KindMovie, Title: "TooLong"}},
		{RelPath: "Movies/Inception (2010).mkv", Parsed: Parsed{Kind: KindMovie, Title: "Inception", Year: 2010}},
	}
	m := stubScannerMatcher{fn: func(_ context.Context, p Parsed) ([]Match, error) {
		switch p.Title {
		case "BadTag":
			return nil, metadata.ErrTMDBNotFound
		case "TooLong":
			return nil, metadata.ErrSearchTooLong
		case "Inception":
			return []Match{{TMDBID: 27205, MediaType: "movie", Title: "Inception", Year: 2010, Score: 100}}, nil
		default:
			return nil, nil
		}
	}}

	status := MatchCandidates(context.Background(), cands, m, false)
	if status != "ok" {
		t.Fatalf("status = %q, want ok", status)
	}
	if cands[2].Match == nil || cands[2].Match.TMDBID != 27205 {
		t.Fatalf("expected Inception to still match after per-file errors, got %+v", cands[2].Match)
	}

	// DeadlineExceeded during Match must report partial, not offline.
	cands2 := []Candidate{
		{RelPath: "Movies/Slow.mkv", Parsed: Parsed{Kind: KindMovie, Title: "Slow"}},
	}
	status2 := MatchCandidates(context.Background(), cands2, stubScannerMatcher{fn: func(context.Context, Parsed) ([]Match, error) {
		return nil, context.DeadlineExceeded
	}}, false)
	if status2 != "partial" || cands2[0].Reason != "match budget reached" {
		t.Fatalf("got status=%q reason=%q, want partial / match budget reached", status2, cands2[0].Reason)
	}

	// Real TMDB outage must still degrade to offline.
	cands3 := []Candidate{
		{RelPath: "Movies/Offline.mkv", Parsed: Parsed{Kind: KindMovie, Title: "Offline"}},
	}
	status3 := MatchCandidates(context.Background(), cands3, stubScannerMatcher{fn: func(context.Context, Parsed) ([]Match, error) {
		return nil, metadata.ErrTMDBUnavailable
	}}, false)
	if status3 != "offline" || cands3[0].Reason != "tmdb unreachable" {
		t.Fatalf("got status=%q reason=%q, want offline / tmdb unreachable", status3, cands3[0].Reason)
	}
}

// Files already in the library must not use up the lookups that new files need.
func TestImportedTitlesDoNotUseTheLookupBudget(t *testing.T) {
	cands := make([]Candidate, 200)
	for i := range cands {
		cands[i] = Candidate{Parsed: Parsed{Kind: KindMovie, Title: fmt.Sprintf("Movie %d", i)}, AlreadyImported: i < 150}
	}
	calls := 0
	m := stubScannerMatcher{fn: func(_ context.Context, p Parsed) ([]Match, error) {
		calls++
		return []Match{{TMDBID: 1, Title: p.Title, Score: 100}}, nil
	}}
	status := MatchCandidates(context.Background(), cands, m, false)
	if status != "ok" || calls != 50 {
		t.Fatalf("status = %q after %d lookups, want ok after 50", status, calls)
	}
	for i := 150; i < len(cands); i++ {
		if cands[i].Match == nil {
			t.Fatalf("new file %d was not looked up: %q", i, cands[i].Reason)
		}
	}
}
