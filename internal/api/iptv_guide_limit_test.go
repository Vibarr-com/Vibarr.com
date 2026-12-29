package api_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestIPTVGuideDefaultsAndCapsChannelLimit(t *testing.T) {
	_, ts := newTestServer(t)
	client := ts.Client()

	resp, err := client.Post(ts.URL+"/api/v1/auth/setup", "application/json", strings.NewReader(`{"setup_token":"api-tests-setup-token","username":"admin","password":"OwnerPassword1!"}`))
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("setup failed: %v", err)
	}
	ownerCookie := resp.Cookies()[0]
	resp.Body.Close()

	do := func(method, path, body string) (int, []byte) {
		t.Helper()
		req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(ownerCookie)
		r, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer r.Body.Close()
		b, _ := io.ReadAll(r.Body)
		return r.StatusCode, b
	}

	var sb strings.Builder
	sb.WriteString("#EXTM3U\n")
	for i := 1; i <= 1050; i++ {
		fmt.Fprintf(&sb, "#EXTINF:-1 tvg-id=\"ch%d\" group-title=\"News\",Channel %04d\nhttp://tv.example/live/%d.ts\n", i, i, i)
	}
	payload, _ := json.Marshal(map[string]any{"name": "Large Lineup", "content": sb.String(), "filename": "large.m3u"})
	if st, b := do("POST", "/api/v1/iptv/playlists", string(payload)); st != http.StatusCreated {
		t.Fatalf("create playlist: HTTP %d: %s", st, b)
	}

	// Without a limit, guide must apply a bounded default (250) instead of returning the entire playlist.
	st, body := do("GET", "/api/v1/player/iptv/guide?hours=3", "")
	if st != http.StatusOK {
		t.Fatalf("guide without limit: HTTP %d: %s", st, body)
	}
	var g struct {
		Channels []json.RawMessage `json:"channels"`
	}
	if err := json.Unmarshal(body, &g); err != nil {
		t.Fatalf("decode guide: %v", err)
	}
	if len(g.Channels) != 250 {
		t.Fatalf("guide without limit returned %d channels, want default 250", len(g.Channels))
	}

	// An oversized limit must be capped at 1000 so the query stays on the narrow guide path.
	st, body = do("GET", "/api/v1/player/iptv/guide?hours=3&limit=9999", "")
	if st != http.StatusOK {
		t.Fatalf("guide with oversized limit: HTTP %d: %s", st, body)
	}
	g.Channels = nil
	if err := json.Unmarshal(body, &g); err != nil {
		t.Fatalf("decode capped guide: %v", err)
	}
	if len(g.Channels) != 1000 {
		t.Fatalf("guide with limit=9999 returned %d channels, want cap 1000", len(g.Channels))
	}
}
