package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
)

const screenTimeTestMovie = "Movies/Solaris (1972)/Solaris (1972).mp4"

func (e *watchStatsTestEnv) limitScreenTime(userID int64, minutes int) {
	e.t.Helper()
	policy := fmt.Sprintf(`{"enabled":true,"daily_limit_min":%d,"tz":"UTC"}`, minutes)
	if err := e.s.db.WriteMain(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE users SET curfew_json = ? WHERE id = ?", policy, userID)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *watchStatsTestEnv) setWatchStats(enabled bool) {
	e.t.Helper()
	rec := e.do(http.MethodPatch, "/api/v1/watch-stats/settings", fmt.Sprintf(`{"enabled":%v}`, enabled), testLoopbackPeer, e.owner, nil)
	if rec.Code != http.StatusOK {
		e.t.Fatalf("PATCH settings = %d: %s", rec.Code, rec.Body.String())
	}
}

// watchFor plays the test movie from the given position, reporting every 30 seconds.
func (e *watchStatsTestEnv) watchFor(user *auth.User, from, seconds float64, paused bool) {
	e.t.Helper()
	req, _ := http.NewRequest(http.MethodPut, "/", nil)
	req.RemoteAddr = testPublicClientA
	for pos := 0.0; pos <= seconds; pos += 30 {
		if pos > 0 {
			e.advance(30 * time.Second)
		}
		e.s.recordWatchProgress(context.Background(), req, user, "", screenTimeTestMovie, from+pos, 7200, false, paused, "direct_play", "Safari")
	}
}

func (e *watchStatsTestEnv) limitReached(user *auth.User) bool {
	e.t.Helper()
	blocked, _, code, _ := e.s.CheckPlaybackPolicy(WithCurfewClock(context.Background(), e.clockNow()), user)
	return blocked && code == "curfew_daily_limit"
}

func (e *watchStatsTestEnv) overviewPlays() int {
	e.t.Helper()
	rec := e.do(http.MethodGet, "/api/v1/watch-stats/overview", "", testLoopbackPeer, e.owner, nil)
	var got struct {
		Totals  watchStatsTotals    `json:"totals"`
		History []watchHistoryEntry `json:"history"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusOK {
		e.t.Fatalf("overview = %d: %v", rec.Code, err)
	}
	if got.Totals.TotalPlays != len(got.History) {
		e.t.Fatalf("overview counts %d plays but lists %d", got.Totals.TotalPlays, len(got.History))
	}
	return got.Totals.TotalPlays
}

func (e *watchStatsTestEnv) assertOnlySecondsKept(userID int64) {
	e.t.Helper()
	var rows int
	var details string
	if err := e.s.db.ReadMain().QueryRow(`
		SELECT COUNT(*), COALESCE(GROUP_CONCAT(username || media_type || title || episode_title || poster_url || rel_path || client_name, ''), '')
		FROM watch_history WHERE user_id = ? AND title_id = 0 AND tmdb_id = 0`, userID,
	).Scan(&rows, &details); err != nil {
		e.t.Fatal(err)
	}
	if rows == 0 || strings.TrimSpace(details) != "" {
		e.t.Fatalf("kept %d rows with details %q, want seconds only", rows, details)
	}
}

func TestDailyLimitStillCountsWithWatchStatsOff(t *testing.T) {
	e := newWatchStatsTestEnv(t)
	kid := &auth.User{ID: e.kidID, Username: "junior", Role: "kid"}
	e.limitScreenTime(e.kidID, 5)
	e.setWatchStats(false)

	e.watchFor(kid, 0, 120, false)
	if e.limitReached(kid) {
		t.Fatal("limit reached after 2 of 5 minutes")
	}
	e.watchFor(kid, 120, 300, false)
	if !e.limitReached(kid) {
		t.Fatal("7 minutes watched with statistics off, but the 5 minute limit was not reached")
	}
	e.assertOnlySecondsKept(e.kidID)

	e.setWatchStats(true)
	if got := e.overviewPlays(); got != 0 {
		t.Fatalf("statistics show %d plays from the time they were off, want 0", got)
	}
}

func TestClearingWatchHistoryKeepsTodaysScreenTime(t *testing.T) {
	e := newWatchStatsTestEnv(t)
	kid := &auth.User{ID: e.kidID, Username: "junior", Role: "kid"}
	alice := &auth.User{ID: e.member1ID, Username: "alice", Role: "member"}
	e.limitScreenTime(e.kidID, 5)
	e.watchFor(kid, 0, 420, false)
	e.watchFor(alice, 0, 420, false)
	if !e.limitReached(kid) {
		t.Fatal("limit not reached after 7 of 5 minutes")
	}

	for _, want := range []int{2, 0} {
		rec := e.do(http.MethodDelete, "/api/v1/watch-stats/history", "", testLoopbackPeer, e.owner, nil)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), fmt.Sprintf(`"deleted":%d`, want)) {
			t.Fatalf("DELETE history = %d: %s, want %d deleted", rec.Code, rec.Body.String(), want)
		}
	}
	if !e.limitReached(kid) {
		t.Fatal("clearing the history handed the kid a fresh daily limit")
	}
	e.assertOnlySecondsKept(e.kidID)
	if got := e.countHistoryRows(); got != 1 {
		t.Fatalf("rows after clear = %d, want only the kid's screen time", got)
	}
	if got := e.overviewPlays(); got != 0 {
		t.Fatalf("statistics show %d plays after clear, want 0", got)
	}

	// The next clear after the day is over removes it too.
	e.advance(72 * time.Hour)
	e.do(http.MethodDelete, "/api/v1/watch-stats/history", "", testLoopbackPeer, e.owner, nil)
	if got := e.countHistoryRows(); got != 0 {
		t.Fatalf("rows after a later clear = %d, want 0", got)
	}
}
