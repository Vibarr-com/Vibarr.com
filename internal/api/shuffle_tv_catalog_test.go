package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db/dbtest"
)

// Asking again, as any viewer, does not read the library tables again, while what a viewer
// finished watching and what a child may see count at once.
func TestShuffleTVReadsTheLibraryOnceForRepeatedCalls(t *testing.T) {
	h := newLocalFeaturesHarness(t)
	_, kidMovieID := seedShuffleLibrary(t, h)
	var seq int
	var name, mainPath string
	if err := h.s.db.Main.QueryRowContext(t.Context(), "PRAGMA database_list").Scan(&seq, &name, &mainPath); err != nil {
		t.Fatal(err)
	}
	counter := dbtest.CountMainStatements(t, h.s.db, mainPath)

	get := func(token, target string) string {
		t.Helper()
		rec := h.do(token, http.MethodGet, target, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("%s = %d %s", target, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := h.s.db.Main.ExecContext(t.Context(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	const unwatchedFilms = "/api/v1/player/pick-tonight?media_type=movie&unwatched=1&mood=action"

	get(h.mem2Token, "/api/v1/player/shuffle-tv")
	if body := get(h.mem1Token, unwatchedFilms); !strings.Contains(body, "Spy Chase") {
		t.Fatalf("an unwatched film is missing: %s", body)
	}
	exec(`INSERT INTO watch_progress (user_id, root_id, rel_path, title_id, media_type, tmdb_id, position_s, duration_s, completed, updated_at)
		SELECT ?, '', 'Movies/Spy Chase (2024)/Spy.Chase.2024.mkv', id, 'movie', 6102, 6900, 6900, 1, '2026-01-01T00:00:00Z' FROM titles WHERE tmdb_id = 6102`, h.member1.ID)
	exec("INSERT INTO kids_title_allowlist (kid_user_id, title_id, created_at) SELECT id, ?, '2026-01-01T00:00:00Z' FROM users WHERE role = 'kid'", kidMovieID)

	counter.Reset()
	if body := get(h.mem1Token, unwatchedFilms); strings.Contains(body, "Spy Chase") {
		t.Fatalf("a film just finished is still offered as unwatched: %s", body)
	}
	if body := get(h.mem2Token, unwatchedFilms); !strings.Contains(body, "Spy Chase") {
		t.Fatalf("another viewer's progress hides the film: %s", body)
	}
	body := get(h.kidToken, "/api/v1/player/shuffle-tv")
	if !strings.Contains(body, "Magical Cartoon Friends") || strings.Contains(body, "Spy Chase") {
		t.Fatalf("child lineup: %s", body)
	}
	exec("DELETE FROM kids_title_allowlist")
	if body := get(h.kidToken, "/api/v1/player/shuffle-tv"); strings.Contains(body, "Magical Cartoon Friends") {
		t.Fatalf("a film taken away from the child is still in the lineup: %s", body)
	}
	for _, q := range counter.Statements() {
		if strings.Contains(q, "overview") {
			t.Errorf("a repeated call read the library again: %s", strings.Join(strings.Fields(q), " "))
		}
	}

	exec("UPDATE titles SET title = 'Spy Chase Returns' WHERE tmdb_id = 6102")
	h.s.invalidateWatchIndex()
	if body := get(h.mem2Token, unwatchedFilms); !strings.Contains(body, "Spy Chase Returns") {
		t.Fatalf("a library change is not picked up: %s", body)
	}
}
