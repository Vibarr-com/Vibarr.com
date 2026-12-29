package api_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// A playlist refresh that would drop most channels answers 409 with a machine-readable code, changes
// nothing, and is applied only when the owner repeats it with confirm_shrink=1.
func TestIPTVPlaylistSyncShrinkNeedsConfirmation(t *testing.T) {
	_, ts := newTestServer(t)
	client := ts.Client()
	resp, err := client.Post(ts.URL+"/api/v1/auth/setup", "application/json", strings.NewReader(`{"setup_token":"api-tests-setup-token","username":"admin","password":"OwnerPassword1!"}`))
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("setup failed: %v", err)
	}
	cookie := resp.Cookies()[0]
	resp.Body.Close()

	var count atomic.Int32
	count.Store(30)
	var up *httptest.Server
	up = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b strings.Builder
		b.WriteString("#EXTM3U\n")
		for i := 0; i < int(count.Load()); i++ {
			fmt.Fprintf(&b, "#EXTINF:-1 tvg-id=\"c%d\",Channel %d\n%s/live/%d.ts\n", i, i, up.URL, i)
		}
		_, _ = io.WriteString(w, b.String())
	}))
	defer up.Close()

	do := func(method, path, body string) (int, map[string]any) {
		t.Helper()
		req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(cookie)
		r, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer r.Body.Close()
		raw, _ := io.ReadAll(r.Body)
		out := map[string]any{}
		_ = json.Unmarshal(raw, &out)
		return r.StatusCode, out
	}
	channelCount := func() int {
		t.Helper()
		req, _ := http.NewRequest("GET", ts.URL+"/api/v1/player/iptv/channels", nil)
		req.AddCookie(cookie)
		r, err := client.Do(req)
		if err != nil {
			t.Fatalf("list channels: %v", err)
		}
		defer r.Body.Close()
		var list []map[string]any
		_ = json.NewDecoder(r.Body).Decode(&list)
		return len(list)
	}

	st, created := do("POST", "/api/v1/iptv/playlists", fmt.Sprintf(`{"name":"P","url":%q}`, up.URL+"/list.m3u"))
	if st != http.StatusCreated || channelCount() != 30 {
		t.Fatalf("create+sync: %d %v", st, created)
	}
	id := int64(created["playlist"].(map[string]any)["id"].(float64))
	syncPath := fmt.Sprintf("/api/v1/iptv/playlists/%d/sync", id)

	count.Store(3)
	st, body := do("POST", syncPath, "")
	if st != http.StatusConflict || body["code"] != "lineup_shrink" {
		t.Fatalf("shrinking refresh: expected 409 lineup_shrink, got %d %v", st, body)
	}
	if body["saved"] != float64(30) || body["received"] != float64(3) || body["would_remove"] != float64(27) {
		t.Fatalf("shrink details wrong: %v", body)
	}
	if n := channelCount(); n != 30 {
		t.Fatalf("refused refresh must keep 30 channels, got %d", n)
	}

	st, body = do("POST", syncPath+"?confirm_shrink=1", "")
	if st != http.StatusOK || channelCount() != 3 {
		t.Fatalf("confirmed refresh: %d %v (channels=%d)", st, body, channelCount())
	}
}
