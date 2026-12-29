package api_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

type savedPlace struct {
	PositionS float64 `json:"position_s"`
	Completed bool    `json:"completed"`
}

// Joining a film part-way on a channel shows as playing, but keeps the viewer's own place in it.
func TestLiveChannelProgressKeepsSavedPlace(t *testing.T) {
	e := newRootsEnv(t)
	const rel = "Movies/Long (2020)/Long (2020).mkv"
	writeFile(t, e.mainDir, rel, "MOVIE")
	put := func(body map[string]any) {
		t.Helper()
		body["path"], body["duration_s"] = rel, 6600
		if code, raw := e.do(t, e.member, "", http.MethodPut, "/api/v1/player/progress", body); code >= 300 {
			t.Fatalf("save = %d %s", code, raw)
		}
	}
	put(map[string]any{"position_s": 1200})
	put(map[string]any{"position_s": 6550, "live_channel": true})

	_, raw := e.do(t, e.member, "", http.MethodGet, "/api/v1/player/progress?path="+strings.ReplaceAll(rel, " ", "%20"), nil)
	var got savedPlace
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.PositionS != 1200 || got.Completed {
		t.Fatalf("after a channel tune-in the saved place is %+v, want 1200 and not watched", got)
	}
	code, raw := e.do(t, e.owner, "", http.MethodGet, "/api/v1/watch-stats/overview", nil)
	if code != http.StatusOK || !strings.Contains(string(raw), `"position_s":6550`) {
		t.Fatalf("the channel viewing is missing from Now Playing: %d %s", code, raw)
	}
}
