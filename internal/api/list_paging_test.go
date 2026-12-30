package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/tv"
)

type listEnvelope[T any] struct {
	Items  []T `json:"items"`
	Total  int `json:"total"`
	Limit  int `json:"limit"`
	Offset int `json:"offset"`
}

func decodeBody[T any](t *testing.T, body []byte) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode %T: %v (%.200s)", out, err, body)
	}
	return out
}

// The whole-list response is written in chunks; it must still be one JSON array holding every movie
// with its slots, newest first, exactly as when it was built in one piece.
func TestMovieListSpansChunksAsOneArray(t *testing.T) {
	srv, _, dbm, ownerC, _, kidC, _ := setupMCPRBACServer(t)
	h := srv.Handler()
	ctx := context.Background()
	const total = 1203
	tx, err := dbm.Main.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= total; i++ {
		res, err := tx.ExecContext(ctx, "INSERT INTO titles (media_type, tmdb_id, title, year, overview, created_at, updated_at) VALUES ('movie', ?, ?, 2020, 'A synopsis.', 'now', 'now')", 70000+i, fmt.Sprintf("Listed Movie %04d", i))
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		if _, err := tx.ExecContext(ctx, "INSERT INTO slots (title_id, label, created_at, updated_at) VALUES (?, 'Default', 'now', 'now')", id); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	rec := doAs(h, http.MethodGet, "/api/v1/movies", "", "", ownerC, nil)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("GET /movies = %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	list := decodeBody[[]movies.Movie](t, rec.Body.Bytes())
	if len(list) != total {
		t.Fatalf("whole list has %d movies, want %d", len(list), total)
	}
	for i, m := range list {
		if i > 0 && m.ID >= list[i-1].ID {
			t.Fatalf("movie %d follows %d, want newest first without repeats", m.ID, list[i-1].ID)
		}
		if len(m.Slots) != 1 || m.Overview == "" {
			t.Fatalf("movie %d lost data: slots=%d overview=%q", m.ID, len(m.Slots), m.Overview)
		}
	}

	compact := decodeBody[[]movies.Movie](t, doAs(h, http.MethodGet, "/api/v1/movies?compact=1", "", "", ownerC, nil).Body.Bytes())
	if len(compact) != total || compact[0].Overview != "" || compact[0].Title == "" {
		t.Fatalf("compact list: %d movies, first = %+v", len(compact), compact[0])
	}

	// An empty library is still an array, never null.
	if body := doAs(h, http.MethodGet, "/api/v1/movies?q=no-such-title", "", "", ownerC, nil).Body.String(); body != "[]\n" {
		t.Fatalf("empty list body = %q, want []", body)
	}

	// A kid sees only allow-listed titles, in both shapes.
	var kidID int64
	if err := dbm.Main.QueryRowContext(ctx, "SELECT id FROM users WHERE username = 'kiddo'").Scan(&kidID); err != nil {
		t.Fatal(err)
	}
	for _, m := range []movies.Movie{list[3], list[700], list[1200]} {
		if _, err := dbm.Main.ExecContext(ctx, "INSERT INTO kids_title_allowlist (kid_user_id, title_id, created_at) VALUES (?, ?, 'now')", kidID, m.ID); err != nil {
			t.Fatal(err)
		}
	}
	kidList := decodeBody[[]movies.Movie](t, doAs(h, http.MethodGet, "/api/v1/movies", "", "", kidC, nil).Body.Bytes())
	if len(kidList) != 3 || kidList[0].ID != list[3].ID || kidList[2].ID != list[1200].ID {
		t.Fatalf("kid whole list = %d movies, want the 3 allowed ones newest first", len(kidList))
	}
	kidPage := decodeBody[listEnvelope[movies.Movie]](t, doAs(h, http.MethodGet, "/api/v1/movies?limit=2&offset=1", "", "", kidC, nil).Body.Bytes())
	if kidPage.Total != 3 || len(kidPage.Items) != 2 || kidPage.Items[0].ID != list[700].ID {
		t.Fatalf("kid page = total %d, %d items; want total 3 and the 2nd and 3rd allowed movies", kidPage.Total, len(kidPage.Items))
	}
}

func TestLibraryListPagesAreCappedAndCounted(t *testing.T) {
	srv, _, dbm, ownerC, _, _, _ := setupMCPRBACServer(t)
	h := srv.Handler()
	ctx := context.Background()
	tx, err := dbm.Main.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 1100; i++ {
		if _, err := tx.ExecContext(ctx, "INSERT INTO titles (media_type, title, year, created_at, updated_at) VALUES ('movie', ?, 2020, 'now', 'now')", fmt.Sprintf("Paged Movie %04d", i)); err != nil {
			t.Fatal(err)
		}
		res, err := tx.ExecContext(ctx, "INSERT INTO titles (media_type, title, year, created_at, updated_at) VALUES ('tv', ?, 2020, 'now', 'now')", fmt.Sprintf("Paged Series %04d", i))
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		if _, err := tx.ExecContext(ctx, "INSERT INTO episodes (title_id, season_number, episode_number, status, created_at, updated_at) VALUES (?, 1, 1, 'available', 'now', 'now')", id); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{"/api/v1/movies", "/api/v1/tv", "/api/v1/tv?summary=1"} {
		sep := "?"
		if path == "/api/v1/tv?summary=1" {
			sep = "&"
		}
		// Asking for more than the maximum page size returns the maximum.
		rec := doAs(h, http.MethodGet, path+sep+"limit=50000", "", "", ownerC, nil)
		capped := decodeBody[listEnvelope[json.RawMessage]](t, rec.Body.Bytes())
		if rec.Code != http.StatusOK || len(capped.Items) != 1000 || capped.Limit != 1000 || capped.Total != 1100 {
			t.Fatalf("%s limit=50000: status %d, %d items, limit %d, total %d; want 1000 items of 1100", path, rec.Code, len(capped.Items), capped.Limit, capped.Total)
		}
		// An offset alone uses the default page size.
		def := decodeBody[listEnvelope[json.RawMessage]](t, doAs(h, http.MethodGet, path+sep+"offset=1050", "", "", ownerC, nil).Body.Bytes())
		if len(def.Items) != 50 || def.Limit != 100 || def.Offset != 1050 {
			t.Fatalf("%s offset=1050: %d items, limit %d, offset %d; want the last 50 with the default limit 100", path, len(def.Items), def.Limit, def.Offset)
		}
		for _, bad := range []string{"limit=0", "limit=-5", "limit=abc", "offset=-1"} {
			if rec := doAs(h, http.MethodGet, path+sep+bad, "", "", ownerC, nil); rec.Code != http.StatusBadRequest {
				t.Fatalf("%s %s = %d, want 400", path, bad, rec.Code)
			}
		}
	}

	search := decodeBody[listEnvelope[movies.Movie]](t, doAs(h, http.MethodGet, "/api/v1/movies?limit=5&q=movie+010", "", "", ownerC, nil).Body.Bytes())
	if search.Total != 10 || len(search.Items) != 5 {
		t.Fatalf("search page: total %d, %d items; want 10 matches, 5 returned", search.Total, len(search.Items))
	}

	page := decodeBody[listEnvelope[tv.Series]](t, doAs(h, http.MethodGet, "/api/v1/tv?limit=3", "", "", ownerC, nil).Body.Bytes())
	if len(page.Items) != 3 || len(page.Items[0].Episodes) != 1 {
		t.Fatalf("tv page: %d series, first has %d episodes; want 3 series with their episodes", len(page.Items), len(page.Items[0].Episodes))
	}
	whole := decodeBody[[]tv.Series](t, doAs(h, http.MethodGet, "/api/v1/tv", "", "", ownerC, nil).Body.Bytes())
	if len(whole) != 1100 || len(whole[1099].Episodes) != 1 {
		t.Fatalf("whole tv list: %d series", len(whole))
	}
}

func TestDownloadHistoryPagesFiltersAndKeepsLegacyShape(t *testing.T) {
	srv, _, dbm, ownerC, _, kidC, _ := setupMCPRBACServer(t)
	h := srv.Handler()
	ctx := context.Background()
	tx, err := dbm.Main.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 1300; i++ {
		state := "imported"
		if i%10 == 0 {
			state = "failed"
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO downloads (release_title, state, created_at, updated_at) VALUES (?, ?, 'now', 'now')", fmt.Sprintf("History.Release.%04d.1080p", i), state); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	type item struct {
		ID           int64  `json:"id"`
		ReleaseTitle string `json:"release_title"`
		State        string `json:"state"`
	}
	legacy := decodeBody[[]item](t, doAs(h, http.MethodGet, "/api/v1/downloads", "", "", ownerC, nil).Body.Bytes())
	if len(legacy) != 50 || legacy[0].ReleaseTitle != "History.Release.1300.1080p" {
		t.Fatalf("legacy list: %d rows, first %q; want the newest 50 as an array", len(legacy), legacy[0].ReleaseTitle)
	}

	second := decodeBody[listEnvelope[item]](t, doAs(h, http.MethodGet, "/api/v1/downloads?limit=200&offset=200", "", "", ownerC, nil).Body.Bytes())
	if second.Total != 1300 || len(second.Items) != 200 || second.Items[0].ReleaseTitle != "History.Release.1100.1080p" {
		t.Fatalf("page 2: total %d, %d rows, first %q", second.Total, len(second.Items), second.Items[0].ReleaseTitle)
	}
	capped := decodeBody[listEnvelope[item]](t, doAs(h, http.MethodGet, "/api/v1/downloads?limit=999999", "", "", ownerC, nil).Body.Bytes())
	if len(capped.Items) != 1000 || capped.Limit != 1000 {
		t.Fatalf("oversized limit returned %d rows (limit %d), want the 1000 maximum", len(capped.Items), capped.Limit)
	}
	failed := decodeBody[listEnvelope[item]](t, doAs(h, http.MethodGet, "/api/v1/downloads?state=failed,blocked", "", "", ownerC, nil).Body.Bytes())
	if failed.Total != 130 || len(failed.Items) != 100 || failed.Items[0].State != "failed" {
		t.Fatalf("state filter: total %d, %d rows; want 130 failed, default page of 100", failed.Total, len(failed.Items))
	}
	found := decodeBody[listEnvelope[item]](t, doAs(h, http.MethodGet, "/api/v1/downloads?q=release.004&state=failed", "", "", ownerC, nil).Body.Bytes())
	if found.Total != 1 || found.Items[0].ReleaseTitle != "History.Release.0040.1080p" {
		t.Fatalf("search + state: total %d, items %+v; want only release 0040", found.Total, found.Items)
	}
	if rec := doAs(h, http.MethodGet, "/api/v1/downloads?limit=0", "", "", ownerC, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("limit=0 = %d, want 400", rec.Code)
	}
	if rec := doAs(h, http.MethodGet, "/api/v1/downloads?limit=10", "", "", kidC, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("kid paged downloads = %d, want 403", rec.Code)
	}
}

func TestBlocklistOlderEntriesAreReachableByPaging(t *testing.T) {
	srv, _, dbm, ownerC, _, _, _ := setupMCPRBACServer(t)
	h := srv.Handler()
	ctx := context.Background()
	tx, err := dbm.Main.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 1250; i++ {
		if _, err := tx.ExecContext(ctx, "INSERT INTO release_blocklist (release_title, indexer_name, media_type, reason, created_at) VALUES (?, 'ix', 'movie', 'bad', 'now')", fmt.Sprintf("Blocked.Release.%04d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	type entry struct {
		ID           int64  `json:"id"`
		ReleaseTitle string `json:"release_title"`
	}
	legacy := decodeBody[[]entry](t, doAs(h, http.MethodGet, "/api/v1/blocklist", "", "", ownerC, nil).Body.Bytes())
	if len(legacy) != 100 || legacy[0].ReleaseTitle != "Blocked.Release.1250" {
		t.Fatalf("legacy list: %d rows, first %q; want the newest 100 as an array", len(legacy), legacy[0].ReleaseTitle)
	}
	oldest := decodeBody[listEnvelope[entry]](t, doAs(h, http.MethodGet, "/api/v1/blocklist?limit=100&offset=1200", "", "", ownerC, nil).Body.Bytes())
	if oldest.Total != 1250 || len(oldest.Items) != 50 || oldest.Items[49].ReleaseTitle != "Blocked.Release.0001" {
		t.Fatalf("last page: total %d, %d rows; want the oldest 50 ending at release 0001", oldest.Total, len(oldest.Items))
	}
	capped := decodeBody[listEnvelope[entry]](t, doAs(h, http.MethodGet, "/api/v1/blocklist?limit=5000", "", "", ownerC, nil).Body.Bytes())
	if len(capped.Items) != 1000 || capped.Limit != 1000 {
		t.Fatalf("oversized limit returned %d rows, want the 1000 maximum", len(capped.Items))
	}
	found := decodeBody[listEnvelope[entry]](t, doAs(h, http.MethodGet, "/api/v1/blocklist?limit=10&q=release.0007", "", "", ownerC, nil).Body.Bytes())
	if found.Total != 1 || found.Items[0].ReleaseTitle != "Blocked.Release.0007" {
		t.Fatalf("search: total %d, items %+v", found.Total, found.Items)
	}
}
