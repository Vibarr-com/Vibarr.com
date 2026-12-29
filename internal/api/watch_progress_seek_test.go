package api_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"
)

func TestWatchProgressKeepsPositionAfterQuickSeek(t *testing.T) {
	e := newRootsEnv(t)
	const rel = "Movies/Seek (2020)/Seek (2020).mkv"
	writeFile(t, e.mainDir, rel, "MOVIE")
	put := func(pos float64) int {
		t.Helper()
		code, raw := e.do(t, e.member, "", http.MethodPut, "/api/v1/player/progress", map[string]any{"path": rel, "position_s": pos, "duration_s": 7200})
		if code != http.StatusOK && code != http.StatusNoContent {
			t.Fatalf("save progress %v: %d %s", pos, code, raw)
		}
		return code
	}
	saved := func() float64 {
		t.Helper()
		code, raw := e.do(t, e.member, "", http.MethodGet, "/api/v1/player/progress?"+url.Values{"path": {rel}}.Encode(), nil)
		if code != http.StatusOK {
			t.Fatalf("get progress: %d %s", code, raw)
		}
		var out struct {
			PositionS float64 `json:"position_s"`
		}
		_ = json.Unmarshal(raw, &out)
		return out.PositionS
	}

	// A short preview is not stored, and must not hold back the next real position.
	if code := put(8); code != http.StatusNoContent {
		t.Fatalf("8 s preview should not be stored, got %d", code)
	}
	put(66)
	if got := saved(); got != 66 {
		t.Fatalf("position after skipping ahead = %v, want 66", got)
	}

	// Small moves within a few seconds are still throttled.
	if code := put(68); code != http.StatusNoContent {
		t.Fatalf("small move right after a save should be throttled, got %d", code)
	}
	// A seek far ahead right after a save is kept.
	put(3600)
	if got := saved(); got != 3600 {
		t.Fatalf("position after a long seek = %v, want 3600", got)
	}
}
