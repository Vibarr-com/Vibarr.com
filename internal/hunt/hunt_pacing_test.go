package hunt

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/decision"
	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/movies"
)

// countingSearcher counts indexer queries and can fail every one of them.
type countingSearcher struct {
	queries int
	fail    bool
	results []indexers.SearchResult
}

func (c *countingSearcher) SearchAllCats(_ context.Context, _ string, _ []int, _ string) ([]indexers.SearchResult, []decision.DecisionVerdict, error) {
	c.queries++
	if c.fail {
		return nil, nil, errors.New("indexer unavailable")
	}
	return c.results, nil, nil
}

type pacingEnv struct {
	h       *Service
	cs      *countingSearcher
	now     time.Time
	slotIDs []int64
	exec    func(query string, args ...any)
}

func newPacingEnv(t *testing.T, movieCount int) *pacingEnv {
	t.Helper()
	cs := &countingSearcher{}
	dbm, movSvc, _, dlSvc, h := newTestEnv(t, cs)
	ctx := context.Background()
	addHeldProvider(t, dlSvc, "Pacing")
	env := &pacingEnv{h: h, cs: cs, now: time.Date(2026, 3, 28, 12, 0, 0, 0, time.UTC)}
	// The clock moves a second on every reading, as a real one does between two searches.
	h.SetClock(func() time.Time {
		env.now = env.now.Add(time.Second)
		return env.now
	})
	env.exec = func(query string, args ...any) {
		t.Helper()
		if _, err := dbm.Main.ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("exec %q: %v", query, err)
		}
	}
	for i := 0; i < movieCount; i++ {
		m, err := movSvc.AddMovie(ctx, movies.AddMovieInput{Title: fmt.Sprintf("Pacing Movie %c", 'A'+i), Year: 2021, Slots: []movies.SlotInput{{Label: "main", Profile: "1080p-direct"}}})
		if err != nil {
			t.Fatalf("AddMovie: %v", err)
		}
		env.slotIDs = append(env.slotIDs, m.Slots[0].ID)
	}
	return env
}

func (e *pacingEnv) hunt(t *testing.T, opts AutoHuntOptions) AutoHuntReport {
	t.Helper()
	rep, err := e.h.AutoHunt(context.Background(), opts)
	if err != nil {
		t.Fatalf("AutoHunt: %v", err)
	}
	return rep
}

// A title that never finds anything is searched once per cooldown, not on every scheduler tick.
func TestAutoHuntCooldownLimitsRepeatedSearches(t *testing.T) {
	env := newPacingEnv(t, 1)
	opts := AutoHuntOptions{MaxItems: 3, MinRetryHours: 6}
	if rep := env.hunt(t, opts); rep.Searched != 1 {
		t.Fatalf("first run should search the missing movie, got %+v", rep)
	}
	perSearch := env.cs.queries
	if perSearch == 0 || perSearch > 6 {
		t.Fatalf("one title search sent %d indexer queries, want 1..6", perSearch)
	}
	// 17 scheduler ticks of 20 minutes stay inside the 6 hour cooldown.
	for tick := 0; tick < 17; tick++ {
		env.now = env.now.Add(20 * time.Minute)
		if rep := env.hunt(t, opts); rep.Searched != 0 || !rep.Skipped {
			t.Fatalf("tick %d searched again inside the cooldown: %+v", tick, rep)
		}
	}
	if env.cs.queries != perSearch {
		t.Fatalf("indexers were queried %d times inside the cooldown, want %d", env.cs.queries, perSearch)
	}
	env.now = env.now.Add(30 * time.Minute)
	if rep := env.hunt(t, opts); rep.Searched != 1 {
		t.Fatalf("search should resume after the cooldown, got %+v", rep)
	}
}

// A day of ticks against failing indexers must stay within one attempt per title per cooldown.
func TestAutoHuntDoesNotHammerFailingIndexers(t *testing.T) {
	env := newPacingEnv(t, 5)
	env.cs.fail = true
	opts := AutoHuntOptions{MaxItems: 3, MinRetryHours: 6}
	for tick := 0; tick < 72; tick++ {
		rep, err := env.h.AutoHunt(context.Background(), opts)
		if err != nil {
			t.Fatalf("AutoHunt: %v", err)
		}
		if rep.Searched > 2 {
			t.Fatalf("tick %d kept searching after two consecutive indexer failures: %+v", tick, rep)
		}
		env.now = env.now.Add(20 * time.Minute)
	}
	// 5 titles, 4 cooldown windows in 24 hours, and a bounded number of query variants per title.
	if limit := 5 * 4 * 6; env.cs.queries > limit {
		t.Fatalf("failing indexers were queried %d times in 24 hours, want at most %d", env.cs.queries, limit)
	}
}

// With no cooldown configured, searches still rotate so one title cannot starve the others.
func TestAutoHuntRotatesTargetsFairly(t *testing.T) {
	env := newPacingEnv(t, 5)
	seen := map[int64]int{}
	for run := 0; run < 5; run++ {
		env.now = env.now.Add(time.Minute)
		for _, item := range env.hunt(t, AutoHuntOptions{MaxItems: 2}).Items {
			seen[item.TargetID]++
		}
	}
	for _, id := range env.slotIDs {
		if seen[id] != 2 {
			t.Fatalf("10 searches over 5 titles should reach each title twice, got %v", seen)
		}
	}
}

// A clock that was ahead and then corrected leaves search stamps in the future; those must not
// keep a title in cooldown until the clock catches up.
func TestAutoHuntCooldownSurvivesClockSetBack(t *testing.T) {
	env := newPacingEnv(t, 1)
	env.exec("UPDATE slots SET last_searched_at = ? WHERE id = ?", env.now.Add(400*24*time.Hour).Format(time.RFC3339Nano), env.slotIDs[0])
	if rep := env.hunt(t, AutoHuntOptions{MaxItems: 3, MinRetryHours: 6}); rep.Searched != 1 {
		t.Fatalf("a search stamp from the future blocked the title: %+v", rep)
	}
	env.now = env.now.Add(time.Hour)
	if rep := env.hunt(t, AutoHuntOptions{MaxItems: 3, MinRetryHours: 6}); rep.Searched != 0 {
		t.Fatalf("the cooldown should apply again once the stamp is current: %+v", rep)
	}
}

// A clock jump forward simply ends the cooldown early; it must not trigger more than one search.
func TestAutoHuntClockJumpForwardSearchesOnce(t *testing.T) {
	env := newPacingEnv(t, 1)
	opts := AutoHuntOptions{MaxItems: 3, MinRetryHours: 6}
	env.hunt(t, opts)
	env.now = env.now.Add(10 * 365 * 24 * time.Hour)
	if rep := env.hunt(t, opts); rep.Searched != 1 {
		t.Fatalf("want one search after the jump, got %+v", rep)
	}
	if rep := env.hunt(t, opts); rep.Searched != 0 {
		t.Fatalf("want no second search right after the jump, got %+v", rep)
	}
}

func TestAutoHuntQueueBrakeAndDailyCapSkipWithoutSearching(t *testing.T) {
	env := newPacingEnv(t, 2)
	stamp := env.now.Format(time.RFC3339Nano)
	env.exec("INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'timezone', '\"UTC\"', ?)", stamp)
	env.exec("INSERT INTO downloads (release_title, protocol, state, size_bytes, created_at, updated_at) VALUES ('Queued.One', 'usenet', 'downloading', ?, ?, ?)", int64(3)<<30, stamp, stamp)
	env.exec("INSERT INTO downloads (release_title, protocol, state, size_bytes, created_at, updated_at) VALUES ('Queued.Two', 'usenet', 'grabbed', ?, ?, ?)", int64(3)<<30, stamp, stamp)

	if rep := env.hunt(t, AutoHuntOptions{MaxItems: 3, MaxActiveQueue: 2}); !rep.Skipped || rep.Searched != 0 {
		t.Fatalf("queue brake should skip the run: %+v", rep)
	}
	if rep := env.hunt(t, AutoHuntOptions{MaxItems: 3, DailyDownloadGB: 6}); !rep.Skipped || rep.Searched != 0 {
		t.Fatalf("daily cap should skip the run: %+v", rep)
	}
	if env.cs.queries != 0 {
		t.Fatalf("a skipped run still sent %d indexer queries", env.cs.queries)
	}
	if rep := env.hunt(t, AutoHuntOptions{MaxItems: 3, MaxActiveQueue: 3, DailyDownloadGB: 7}); rep.Skipped || rep.Searched != 2 {
		t.Fatalf("limits not yet reached should allow the run: %+v", rep)
	}
	// The daily cap counts the day in the configured time zone: the same downloads no longer count after its midnight.
	env.now = time.Date(2026, 3, 29, 0, 0, 1, 0, time.UTC)
	if rep := env.hunt(t, AutoHuntOptions{MaxItems: 3, DailyDownloadGB: 6}); rep.Skipped {
		t.Fatalf("daily cap should reset at midnight: %+v", rep)
	}
}
