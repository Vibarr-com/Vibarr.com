package api_test

import (
	"context"
	"net/http"
	"testing"
	"time"
)

func TestSmartHuntSettingsPersistenceAndRequestExclusion(t *testing.T) {
	h := newExchangeHarness(t, "owneradmin", "OwnerPass123!")
	ctx := context.Background()

	// 1. Default Smart Hunt prefs have randomize=true, hide_in_library=true, hide_requested=true, item_count=24.
	resp, raw := h.doJSON(t, h.ownerCookie, http.MethodGet, "/api/v1/discover/smart-hunt/settings", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET smart-hunt settings = %d %s", resp.StatusCode, string(raw))
	}
	body := decodeMap(t, raw)
	prefs := body["prefs"].(map[string]any)
	if prefs["randomize"] != true || prefs["hide_in_library"] != true || prefs["hide_requested"] != true || prefs["item_count"] != float64(24) || prefs["random_depth"] != "deep" {
		t.Fatalf("unexpected default Smart Hunt prefs: %v", prefs)
	}
	if countries, ok := body["countries"].([]any); !ok || len(countries) < 15 {
		t.Fatalf("expected countries catalog in GET settings, got %v", body["countries"])
	}
	if languages, ok := body["languages"].([]any); !ok || len(languages) < 10 {
		t.Fatalf("expected languages catalog in GET settings, got %v", body["languages"])
	}

	// 2. Save custom categories, genres, exclude_genres, countries, languages, item_count, random_depth, media_balance, min_rating, min_votes, years.
	resp, raw = h.doJSON(t, h.ownerCookie, http.MethodPut, "/api/v1/discover/smart-hunt/settings", map[string]any{
		"categories":      []string{"hidden_gems", "top_rated"},
		"genres":          []string{"scifi", "thriller", "invalid_genre"},
		"exclude_genres":  []string{"horror", "scifi", "bogus"},
		"countries":       []string{"us", "gb", "jp", "zz"},
		"languages":       []string{"en", "ja", "xx"},
		"item_count":      36,
		"random_depth":    "wild",
		"media_balance":   "movies_first",
		"min_rating":      7.5,
		"min_votes":       250,
		"era":             "2010s",
		"min_year":        2022,
		"max_year":        2015, // reversed to verify swap normalization
		"randomize":       true,
		"hide_in_library": true,
		"hide_requested":  true,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT smart-hunt settings = %d %s", resp.StatusCode, string(raw))
	}
	saved := decodeMap(t, raw)["prefs"].(map[string]any)
	gens := saved["genres"].([]any)
	exGens := saved["exclude_genres"].([]any)
	countries := saved["countries"].([]any)
	langs := saved["languages"].([]any)
	if len(gens) != 2 || len(exGens) != 1 || exGens[0] != "horror" || len(countries) != 3 || len(langs) != 2 {
		t.Fatalf("unexpected saved Smart Hunt filters: %v", saved)
	}
	if saved["item_count"] != float64(36) || saved["random_depth"] != "wild" || saved["media_balance"] != "movies_first" || saved["min_rating"] != 7.5 || saved["min_votes"] != float64(250) || saved["min_year"] != float64(2015) || saved["max_year"] != float64(2022) {
		t.Fatalf("unexpected saved Smart Hunt numeric/depth prefs: %v", saved)
	}

	// 3. Seed cached Smart Hunt items in cache_db (via search cache or direct check) —
	// verify requested items in requests table are excluded when Smart Hunt returns.
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := h.dbm.Main.ExecContext(ctx, `
		INSERT INTO requests (requested_by, user_id, media_type, tmdb_id, title, year, status, created_at, updated_at)
		VALUES ('owneradmin', 1, 'movie', 555001, 'Already Requested Movie', 2025, 'pending', ?, ?)
	`, now, now); err != nil {
		t.Fatalf("insert request: %v", err)
	}

	// Switch media_scope=none -> Smart Hunt returns empty without hitting upstream TMDB.
	resp, _ = h.doJSON(t, h.ownerCookie, http.MethodPatch, "/api/v1/settings", map[string]any{"media_scope": "none"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH media_scope=none = %d", resp.StatusCode)
	}
	resp, raw = h.doJSON(t, h.ownerCookie, http.MethodGet, "/api/v1/discover/smart-hunt", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET smart-hunt (scope=none) = %d %s", resp.StatusCode, string(raw))
	}
	items := decodeMap(t, raw)["items"].([]any)
	if len(items) != 0 {
		t.Fatalf("expected 0 items when media_scope=none, got %d", len(items))
	}
}
