package api_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// A member must get a plain message when the server fails, never database text.
func TestWatchMemberErrorsHideDatabaseText(t *testing.T) {
	const rel = "Movies/Plain (2020)/Plain (2020).mkv"
	q := "?" + url.Values{"path": {rel}}.Encode()
	type call struct {
		method, path string
		body         any
	}
	for table, calls := range map[string][]call{
		"watch_progress": {
			{http.MethodGet, "/api/v1/player/progress" + q, nil},
			{http.MethodDelete, "/api/v1/player/progress" + q, nil},
			{http.MethodPut, "/api/v1/player/progress", map[string]any{"path": rel, "position_s": 600, "duration_s": 7200}},
			{http.MethodGet, "/api/v1/player/continue-watching", nil},
		},
		"channel_items": {
			{http.MethodGet, "/api/v1/channels/1/items", nil},
		},
	} {
		e := newRootsEnv(t)
		writeFile(t, e.mainDir, rel, "MOVIE")
		if _, err := e.dbm.Main.Exec("ALTER TABLE " + table + " RENAME TO " + table + "_gone"); err != nil {
			t.Fatalf("rename %s: %v", table, err)
		}
		for _, c := range calls {
			code, raw := e.do(t, e.member, "", c.method, c.path, c.body)
			if code != http.StatusInternalServerError {
				t.Errorf("%s %s: status %d, want 500 (%s)", c.method, c.path, code, raw)
				continue
			}
			low := strings.ToLower(string(raw))
			for _, leak := range []string{"sql", "no such table", table} {
				if strings.Contains(low, leak) {
					t.Errorf("%s %s: answer shows database text %q: %s", c.method, c.path, leak, raw)
				}
			}
		}
	}
}
