package api

import (
	"context"
	"database/sql"
	"testing"
	"time"
)

func TestScreenTimeCountsOnlySecondsAfterLocalMidnight(t *testing.T) {
	env := newSupporterTestEnv(t)
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	at := func(day, hour, minute int) time.Time { return time.Date(2026, 5, day, hour, minute, 0, 0, loc) }
	add := func(key string, start, end time.Time, sec int) {
		t.Helper()
		if err := env.srv.db.WriteMain(context.Background(), func(tx *sql.Tx) error {
			_, err := tx.Exec(`INSERT INTO watch_history (session_key, user_id, started_at, updated_at, watched_sec) VALUES (?, ?, ?, ?, ?)`,
				key, env.kidID, start.UTC().Format(time.RFC3339), end.UTC().Format(time.RFC3339), sec)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want int) {
		t.Helper()
		if got := env.srv.watchedSecondsToday(context.Background(), env.kidID, at(11, 14, 0)); got != want {
			t.Fatalf("watched today = %d s, want %d s", got, want)
		}
	}

	add("over-midnight", at(10, 22, 30), at(11, 0, 10), 100*60)
	check(10 * 60)
	add("over-midnight-paused", at(10, 23, 50), at(11, 0, 20), 5*60)
	check(15 * 60)
	add("same-day", at(11, 9, 0), at(11, 9, 30), 40*60)
	check(55 * 60)
}
