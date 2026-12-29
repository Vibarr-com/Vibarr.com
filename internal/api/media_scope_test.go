package api_test

import (
	"encoding/json"
	"net/http"
	"testing"
)

func TestMediaScopeSettingAndDiscoverNone(t *testing.T) {
	h := newExchangeHarness(t, "owneradmin", "OwnerPass123!")

	// Default is "both"
	resp, raw := h.doJSON(t, h.ownerCookie, http.MethodGet, "/api/v1/settings", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/settings = %d", resp.StatusCode)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal settings: %v", err)
	}
	if got["media_scope"] != "both" {
		t.Fatalf("default media_scope = %v, want both", got["media_scope"])
	}

	// Invalid value rejected with 400
	resp, _ = h.doJSON(t, h.ownerCookie, http.MethodPatch, "/api/v1/settings", map[string]any{
		"media_scope": "podcasts",
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid media_scope = %d, want 400", resp.StatusCode)
	}

	// Valid values: movies, tv, none
	for _, want := range []string{"movies", "tv", "none"} {
		resp, raw = h.doJSON(t, h.ownerCookie, http.MethodPatch, "/api/v1/settings", map[string]any{
			"media_scope": want,
		})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("PATCH media_scope=%s failed: %d %s", want, resp.StatusCode, string(raw))
		}
		var saved map[string]any
		_ = json.Unmarshal(raw, &saved)
		if saved["media_scope"] != want {
			t.Fatalf("saved media_scope = %v, want %s", saved["media_scope"], want)
		}
	}

	// When media_scope="none", Smart Hunt & Trending immediately return empty without calling upstream
	for _, ep := range []string{"/api/v1/discover/smart-hunt", "/api/v1/discover/trending", "/api/v1/discover/movies", "/api/v1/discover/tv"} {
		resp, raw = h.doJSON(t, h.ownerCookie, http.MethodGet, ep, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s under media_scope=none = %d: %s", ep, resp.StatusCode, string(raw))
		}
		var body struct {
			Items []any `json:"items"`
		}
		_ = json.Unmarshal(raw, &body)
		if len(body.Items) != 0 {
			t.Fatalf("GET %s under media_scope=none returned %d items, want 0", ep, len(body.Items))
		}
	}
}
