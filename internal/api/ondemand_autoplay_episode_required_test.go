package api_test

import (
	"net/http"
	"testing"
)

func TestOnDemandAutoPlayShowWithoutEpisodeIsRejected(t *testing.T) {
	h := newExchangeHarness(t, "owneradmin", "OwnerPass123!")

	resp, raw := h.doJSON(t, h.ownerCookie, http.MethodPatch, "/api/v1/settings", map[string]any{
		"delivery_mode": "ondemand",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH delivery_mode=ondemand = %d %s", resp.StatusCode, string(raw))
	}
	resp, raw = h.doJSON(t, h.ownerCookie, http.MethodPost, "/api/v1/tv", map[string]any{
		"title":           "Example Show",
		"year":            2026,
		"initial_seasons": 1,
		"eps_per_season":  2,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/v1/tv = %d %s", resp.StatusCode, string(raw))
	}
	seriesID := int64(decodeMap(t, raw)["id"].(float64))

	// A saved show-level source must not be played for a show with no episode chosen.
	resp, raw = h.doJSON(t, h.ownerCookie, http.MethodPost, "/api/v1/ondemand/sources", map[string]any{
		"media_type":    "tv",
		"title_id":      seriesID,
		"protocol":      "torrent",
		"release_title": "Example.Show.S01E02.1080p.WEB-DL.H264-GRP",
		"source_uri":    "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
		"probe_now":     false,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("attach source = %d %s", resp.StatusCode, string(raw))
	}

	for _, body := range []map[string]any{
		{"media_type": "tv", "title_id": seriesID},
		{"media_type": "tv", "title_id": seriesID, "episode_id": 0},
		{"media_type": "tv", "title_id": seriesID, "episode_id": -4},
	} {
		resp, raw = h.doJSON(t, h.ownerCookie, http.MethodPost, "/api/v1/ondemand/auto-play", body)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("auto-play %v = %d %s, want 400", body, resp.StatusCode, string(raw))
		}
	}

	// Searching the indexers for a show needs an episode too, or any release sharing its words is saved.
	resp, raw = h.doJSON(t, h.ownerCookie, http.MethodPost, "/api/v1/ondemand/discover", map[string]any{
		"media_type": "tv", "title_id": seriesID, "episode_id": 0,
	})
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("discover without an episode = %d %s, want 404", resp.StatusCode, string(raw))
	}
}
