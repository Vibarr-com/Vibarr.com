package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/db/dbtest"
)

// countCacheStatements routes the server's cache reads through a connection that records statements.
func countCacheStatements(t *testing.T, h *playlistsFeaturesHarness) *dbtest.StatementCounter {
	t.Helper()
	var seq int
	var name, path string
	if err := h.s.db.Cache.QueryRow("PRAGMA database_list").Scan(&seq, &name, &path); err != nil {
		t.Fatal(err)
	}
	holder := &db.Manager{Main: h.s.db.Cache}
	counter := dbtest.CountMainStatements(t, holder, path)
	h.s.db.Cache = holder.Main
	return counter
}

func genreCacheReads(c *dbtest.StatementCounter) int {
	n := 0
	for _, q := range c.Statements() {
		if strings.Contains(q, "payload_json FROM tmdb_cache WHERE kind IN") {
			n++
		}
	}
	return n
}

func TestPlaylistItemsReadGenreCacheOncePerRequest(t *testing.T) {
	h := newPlaylistsFeaturesHarness(t)
	ctx := context.Background()
	const items = 40
	now := "2026-01-02T03:04:05Z"

	var titleID, horrorID int64
	if err := h.s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		add := func(tmdb int, name string, id *int64) error {
			return tx.QueryRow(
				`INSERT INTO titles (media_type, tmdb_id, title, year, created_at, updated_at)
				 VALUES ('movie', ?, ?, 2020, ?, ?) RETURNING id`, tmdb, name, now, now).Scan(id)
		}
		if err := add(8101, "Quiet Harbor", &titleID); err != nil {
			return err
		}
		if err := add(8102, "Night Cellar", &horrorID); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE users SET prefs_json = '{"blocked_genres":["horror"]}' WHERE id = ?`, h.member2.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	h.seedTMDBCache("showcase:movie:8101:en-US", "showcase", map[string]any{"tmdb_id": 8101, "media_type": "movie", "genres": []string{"Drama"}})
	h.seedTMDBCache("showcase:movie:8102:en-US", "showcase", map[string]any{"tmdb_id": 8102, "media_type": "movie", "genres": []string{"Horror"}})
	counter := countCacheStatements(t, h)

	one := fmt.Sprintf(`{"title_id":%d}`, titleID)
	many := `{"items":[` + strings.TrimSuffix(strings.Repeat(one+",", items), ",") + `]}`
	for _, tc := range []struct {
		name, token string
		maxReads    int
	}{
		{"nothing blocked", h.mem1Token, 0},
		{"genres blocked", h.mem2Token, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := h.call(tc.token, http.MethodPost, "/api/v1/playlists", `{"name":"Wanted"}`)
			var pl UserPlaylistDetail
			if err := json.Unmarshal(rec.Body.Bytes(), &pl); err != nil || pl.ID == 0 {
				t.Fatalf("create playlist = %d %s", rec.Code, rec.Body.String())
			}
			path := fmt.Sprintf("/api/v1/playlists/%d", pl.ID)

			counter.Reset()
			if rec := h.call(tc.token, http.MethodPost, path+"/items", many); rec.Code != http.StatusCreated {
				t.Fatalf("add items = %d %s", rec.Code, rec.Body.String())
			}
			if got := genreCacheReads(counter); got > tc.maxReads {
				t.Errorf("adding %d items read the genre cache %d times, want at most %d", items, got, tc.maxReads)
			}
			for _, p := range []string{"/api/v1/playlists", path} {
				counter.Reset()
				if rec := h.call(tc.token, http.MethodGet, p, ""); rec.Code != http.StatusOK {
					t.Fatalf("GET %s = %d", p, rec.Code)
				}
				if got := genreCacheReads(counter); got > tc.maxReads {
					t.Errorf("GET %s read the genre cache %d times, want at most %d", p, got, tc.maxReads)
				}
			}
		})
	}

	// The blocked genre is still refused, and still hidden when it was stored before the block.
	rec := h.call(h.mem2Token, http.MethodPost, "/api/v1/playlists", `{"name":"Checked"}`)
	var pl UserPlaylistDetail
	if err := json.Unmarshal(rec.Body.Bytes(), &pl); err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/api/v1/playlists/%d", pl.ID)
	if rec := h.call(h.mem2Token, http.MethodPost, path+"/items", fmt.Sprintf(`{"title_id":%d}`, horrorID)); rec.Code != http.StatusForbidden {
		t.Fatalf("adding a blocked title = %d, want 403", rec.Code)
	}
	if err := h.s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO user_playlist_items (playlist_id, position, media_type, title_id, episode_id, rel_path, root_id, added_at)
			VALUES (?, 0, 'movie', ?, 0, '', '', ?)`, pl.ID, horrorID, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	rec = h.call(h.mem2Token, http.MethodGet, path, "")
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "Night Cellar") {
		t.Fatalf("stored blocked title was listed: %d %s", rec.Code, rec.Body.String())
	}

	// Another profile's playlist is refused before any item is looked at.
	counter.Reset()
	if rec := h.call(h.mem2Token, http.MethodPost, "/api/v1/playlists/999999/items", many); rec.Code != http.StatusNotFound {
		t.Fatalf("adding to a missing playlist = %d, want 404", rec.Code)
	}
	if got := genreCacheReads(counter); got != 0 {
		t.Errorf("a missing playlist read the genre cache %d times, want 0", got)
	}
}
