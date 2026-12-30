package hunt

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/decision"
	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/movies"
)

type spyAutoCtxSearcher struct {
	mu        sync.Mutex
	autoFlags []bool
	lastFirst time.Time
	firstSec  time.Time
}

func (s *spyAutoCtxSearcher) SearchAllCats(ctx context.Context, query string, _ []int, _ string) ([]indexers.SearchResult, []decision.DecisionVerdict, error) {
	now := time.Now()
	s.mu.Lock()
	s.autoFlags = append(s.autoFlags, indexers.IsAutoHuntOnly(ctx))
	if len(query) >= 5 && query[:5] == "First" {
		s.lastFirst = now
	}
	if len(query) >= 6 && query[:6] == "Second" && s.firstSec.IsZero() {
		s.firstSec = now
	}
	s.mu.Unlock()
	return nil, nil, nil
}

func TestAutoHuntSetsAutoHuntOnlyContextAndPacesBetweenTargets(t *testing.T) {
	spy := &spyAutoCtxSearcher{}
	_, movSvc, _, _, h := newTestEnv(t, spy)
	ctx := context.Background()

	if _, err := movSvc.AddMovie(ctx, movies.AddMovieInput{Title: "First Film", Year: 2023}); err != nil {
		t.Fatalf("AddMovie 1: %v", err)
	}
	if _, err := movSvc.AddMovie(ctx, movies.AddMovieInput{Title: "Second Film", Year: 2024}); err != nil {
		t.Fatalf("AddMovie 2: %v", err)
	}

	delay := 40 * time.Millisecond
	rep, err := h.AutoHunt(ctx, AutoHuntOptions{
		DryRun:      true,
		MaxItems:    2,
		SearchDelay: delay,
	})
	if err != nil {
		t.Fatalf("AutoHunt: %v", err)
	}
	if rep.Searched != 2 {
		t.Fatalf("expected 2 searched targets, got %+v", rep)
	}
	if len(spy.autoFlags) < 2 {
		t.Fatalf("expected >=2 search calls, got %d", len(spy.autoFlags))
	}
	for i, flag := range spy.autoFlags {
		if !flag {
			t.Fatalf("search call %d missing WithAutoHuntOnly context flag", i)
		}
	}
	if spy.lastFirst.IsZero() || spy.firstSec.IsZero() {
		t.Fatalf("expected both First and Second targets searched, got lastFirst=%v firstSec=%v", spy.lastFirst, spy.firstSec)
	}
	gap := spy.firstSec.Sub(spy.lastFirst)
	if gap < delay-5*time.Millisecond {
		t.Fatalf("expected >=%v pacing gap between target 1 and target 2, got %v", delay, gap)
	}
}
