package api_test

import (
	"fmt"
	"net/http"
	"testing"
	"time"
)

// Saving a position trims old unfinished entries only; what the user has watched stays watched.
func TestWatchProgressCapKeepsFinishedItems(t *testing.T) {
	e := newRootsEnv(t)
	var memberID int64
	if err := e.dbm.Main.QueryRow("SELECT id FROM users WHERE role = 'member'").Scan(&memberID); err != nil {
		t.Fatal(err)
	}
	tx, err := e.dbm.Main.Begin()
	if err != nil {
		t.Fatal(err)
	}
	base := time.Now().UTC().Add(-1000 * time.Hour)
	for i := 0; i < 520; i++ {
		for completed := 0; completed <= 1; completed++ {
			if _, err := tx.Exec("INSERT INTO watch_progress (user_id, rel_path, position_s, duration_s, completed, updated_at) VALUES (?, ?, 600, 7200, ?, ?)",
				memberID, fmt.Sprintf("Movies/%d-%03d.mkv", completed, i), completed, base.Add(time.Duration(i)*time.Minute).Format(time.RFC3339Nano)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	count := func(completed int) (n int) {
		t.Helper()
		if err := e.dbm.Main.QueryRow("SELECT COUNT(*) FROM watch_progress WHERE user_id = ? AND completed = ?", memberID, completed).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	save := func(rel string, pos float64) {
		t.Helper()
		writeFile(t, e.mainDir, rel, "MOVIE")
		if code, raw := e.do(t, e.member, "", http.MethodPut, "/api/v1/player/progress", map[string]any{"path": rel, "position_s": pos, "duration_s": 7200}); code >= 300 {
			t.Fatalf("save %s: %d %s", rel, code, raw)
		}
	}
	save("Movies/Finished Now.mkv", 7200)
	if got := count(1); got != 521 {
		t.Fatalf("finished items after finishing one more = %d, want 521", got)
	}
	save("Movies/Started Now.mkv", 600)
	if got := count(1); got != 521 {
		t.Fatalf("finished items after starting another film = %d, want 521", got)
	}
	if got := count(0); got != 500 {
		t.Fatalf("unfinished items = %d, want the newest 500", got)
	}
}
