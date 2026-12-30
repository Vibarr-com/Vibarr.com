package api_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// A saved position can never be longer than the longest video the server accepts.
func TestWatchProgressRejectsImpossiblePosition(t *testing.T) {
	e := newRootsEnv(t)
	const rel = "Movies/Long (2020)/Long (2020).mkv"
	writeFile(t, e.mainDir, rel, "MOVIE")
	code, raw := e.do(t, e.member, "", http.MethodPut, "/api/v1/player/progress", map[string]any{"path": rel, "position_s": 1e12, "duration_s": 0})
	if code != http.StatusBadRequest {
		t.Fatalf("position of 1e12 s with no duration: status %d, want 400 (%s)", code, raw)
	}
	code, raw = e.do(t, e.member, "", http.MethodPut, "/api/v1/player/progress", map[string]any{"path": rel, "position_s": 600, "duration_s": 0})
	if code != http.StatusOK {
		t.Fatalf("ordinary position with unknown duration: status %d, want 200 (%s)", code, raw)
	}
}

// Opening a finished film for a few seconds does not take its watched mark away.
func TestShortLookKeepsWatchedMark(t *testing.T) {
	e := newRootsEnv(t)
	const seen, half = "Movies/Seen (2020)/Seen (2020).mkv", "Movies/Half (2020)/Half (2020).mkv"
	put := func(rel string, pos float64) {
		t.Helper()
		code, raw := e.do(t, e.member, "", http.MethodPut, "/api/v1/player/progress", map[string]any{"path": rel, "position_s": pos, "duration_s": 3600})
		if code >= 300 {
			t.Fatalf("save = %d %s", code, raw)
		}
	}
	saved := func(rel string) (p savedPlace) {
		t.Helper()
		_, raw := e.do(t, e.member, "", http.MethodGet, "/api/v1/player/progress?path="+strings.ReplaceAll(rel, " ", "%20"), nil)
		if err := json.Unmarshal(raw, &p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	writeFile(t, e.mainDir, seen, "MOVIE")
	writeFile(t, e.mainDir, half, "MOVIE")
	put(seen, 3550)
	put(seen, 16)
	if got := saved(seen); !got.Completed {
		t.Fatalf("a look of 16 s left %+v, want still watched", got)
	}
	put(half, 1800)
	put(half, 16)
	if got := saved(half); got.PositionS != 16 {
		t.Fatalf("going back to 16 s in an unfinished film left %+v", got)
	}
	put(seen, 600)
	if got := saved(seen); got.Completed || got.PositionS != 600 {
		t.Fatalf("watching it again left %+v, want 600 s and not watched", got)
	}
}

func TestShortLookOnDeviceKeepsWatchedMark(t *testing.T) {
	h := newExchangeHarness(t, "owner1", "OwnerPass123!")
	seedWatchMovie(t, h, "Heat", []byte("HEAT"))
	dev := pairDevice(t, h)
	key := catalogItems(t, dev)[0].ProgressKey
	for _, pos := range []float64{7150, 16} {
		resp, raw := dev.do(t, http.MethodPut, "/api/v1/watch/v1/progress", map[string]any{"progress_key": key, "position_s": pos, "duration_s": 7200}, nil)
		if resp.StatusCode >= 300 {
			t.Fatalf("save = %d %s", resp.StatusCode, raw)
		}
	}
	var completed bool
	if err := h.dbm.Main.QueryRow("SELECT completed FROM watch_progress WHERE rel_path = ?", key).Scan(&completed); err != nil {
		t.Fatal(err)
	}
	if !completed {
		t.Fatal("a look of 16 s on a paired device removed the watched mark")
	}
}
