package api_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestIPTVRoutesRBACKidsAndRedaction(t *testing.T) {
	_, ts := newTestServer(t)
	client := ts.Client()

	resp, err := client.Post(ts.URL+"/api/v1/auth/setup", "application/json", strings.NewReader(`{"setup_token":"api-tests-setup-token","username":"admin","password":"OwnerPassword1!"}`))
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("setup failed: %v", err)
	}
	ownerCookie := resp.Cookies()[0]
	resp.Body.Close()

	do := func(c *http.Cookie, method, path, body string) (int, []byte) {
		t.Helper()
		req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if c != nil {
			req.AddCookie(c)
		}
		r, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer r.Body.Close()
		b, _ := io.ReadAll(r.Body)
		return r.StatusCode, b
	}

	mkUser := func(name, role string) *http.Cookie {
		st, b := do(ownerCookie, "POST", "/api/v1/users", fmt.Sprintf(`{"username":%q,"password":"UserPassword1!","role":%q}`, name, role))
		if st != http.StatusCreated {
			t.Fatalf("create %s: %d %s", role, st, b)
		}
		lr, err := client.Post(ts.URL+"/api/v1/auth/login", "application/json", strings.NewReader(fmt.Sprintf(`{"username":%q,"password":"UserPassword1!"}`, name)))
		if err != nil || lr.StatusCode != http.StatusOK {
			t.Fatalf("login %s failed", name)
		}
		defer lr.Body.Close()
		return lr.Cookies()[0]
	}
	kidCookie := mkUser("kiddo", "kid")
	memberCookie := mkUser("viewer", "member")

	// Unauthenticated callers get nothing.
	for _, p := range []string{"/api/v1/player/iptv/channels", "/api/v1/player/iptv/guide", "/api/v1/player/iptv/stream/1", "/api/v1/iptv/playlists"} {
		if st, _ := do(nil, "GET", p, ""); st != http.StatusUnauthorized {
			t.Errorf("unauthenticated GET %s: expected 401, got %d", p, st)
		}
	}

	m3u := "#EXTM3U\n" +
		`#EXTINF:-1 tvg-id="news" group-title="News",News 24` + "\n" + "http://tv.example:8080/live/alice/s3cret/1.ts\n" +
		`#EXTINF:-1 tvg-id="toons" group-title="Kids",Toon Time` + "\n" + "http://tv.example:8080/live/alice/s3cret/2.ts\n"
	body, _ := json.Marshal(map[string]any{"name": "Home", "content": m3u, "filename": "home.m3u"})

	// Members and kids cannot manage sources.
	for _, c := range []*http.Cookie{kidCookie, memberCookie} {
		if st, _ := do(c, "POST", "/api/v1/iptv/playlists", string(body)); st != http.StatusForbidden {
			t.Fatalf("non-owner create playlist: expected 403, got %d", st)
		}
		if st, _ := do(c, "PATCH", "/api/v1/iptv/channels/1", `{"kid_safe":true}`); st != http.StatusForbidden {
			t.Fatalf("non-owner patch channel: expected 403, got %d", st)
		}
		if st, _ := do(c, "GET", "/api/v1/iptv/epg", ""); st != http.StatusForbidden {
			t.Fatalf("non-owner list epg: expected 403, got %d", st)
		}
	}

	st, b := do(ownerCookie, "POST", "/api/v1/iptv/playlists", string(body))
	if st != http.StatusCreated {
		t.Fatalf("owner create playlist: %d %s", st, b)
	}
	var created struct {
		Playlist struct {
			ID           int64 `json:"id"`
			ChannelCount int   `json:"channel_count"`
		} `json:"playlist"`
		Sync *struct {
			Count int `json:"count"`
		} `json:"sync"`
	}
	_ = json.Unmarshal(b, &created)
	if created.Sync == nil || created.Sync.Count != 2 || created.Playlist.ChannelCount != 2 {
		t.Fatalf("expected auto-sync of 2 channels: %s", b)
	}

	// URL source with credentials is write-only.
	st, b = do(ownerCookie, "POST", "/api/v1/iptv/playlists?sync=0", `{"name":"Remote","url":"http://bob:pw123@tv.example/get.php?username=bob&password=pw123"}`)
	if st != http.StatusCreated || strings.Contains(string(b), "pw123") {
		t.Fatalf("url playlist create leaked secret or failed: %d %s", st, b)
	}
	st, b = do(ownerCookie, "GET", "/api/v1/iptv/playlists", "")
	if st != http.StatusOK || strings.Contains(string(b), "pw123") || !strings.Contains(string(b), "redacted_url") {
		t.Fatalf("playlist list leaked secret: %d %s", st, b)
	}
	if st, b = do(ownerCookie, "POST", "/api/v1/iptv/playlists", `{"url":"file:///etc/passwd"}`); st != http.StatusBadRequest {
		t.Fatalf("file:// url must be 400, got %d %s", st, b)
	}

	// Household accounts watch only once the owner has switched Live TV on for them.
	if st, b = do(ownerCookie, "PATCH", "/api/v1/settings", `{"iptv_for_members":true}`); st != http.StatusOK {
		t.Fatalf("enable household Live TV: %d %s", st, b)
	}

	// Member sees both channels with no upstream details.
	st, b = do(memberCookie, "GET", "/api/v1/player/iptv/channels", "")
	var memberList []map[string]any
	_ = json.Unmarshal(b, &memberList)
	if st != http.StatusOK || len(memberList) != 2 {
		t.Fatalf("member channels: %d %s", st, b)
	}
	if strings.Contains(string(b), "s3cret") || strings.Contains(string(b), "tv.example") || strings.Contains(string(b), "redacted_url") {
		t.Fatalf("member channel list leaks upstream: %s", b)
	}
	// Owner sees redacted source URLs only.
	st, b = do(ownerCookie, "GET", "/api/v1/player/iptv/channels?group=Kids", "")
	var ownerList []map[string]any
	_ = json.Unmarshal(b, &ownerList)
	if st != http.StatusOK || len(ownerList) != 1 || strings.Contains(string(b), "s3cret") || !strings.Contains(string(b), "redacted_url") {
		t.Fatalf("owner channel list: %d %s", st, b)
	}
	toonID := int64(ownerList[0]["id"].(float64))

	// Kid sees nothing until the owner marks a channel kid-safe.
	st, b = do(kidCookie, "GET", "/api/v1/player/iptv/channels", "")
	if st != http.StatusOK || strings.TrimSpace(string(b)) != "[]" {
		t.Fatalf("kid should see no channels: %d %s", st, b)
	}
	if st, _ = do(kidCookie, "GET", fmt.Sprintf("/api/v1/player/iptv/stream/%d", toonID), ""); st != http.StatusNotFound {
		t.Fatalf("kid stream of non-kid-safe channel: expected 404, got %d", st)
	}
	if st, b = do(ownerCookie, "PATCH", fmt.Sprintf("/api/v1/iptv/channels/%d", toonID), `{"kid_safe":true}`); st != http.StatusOK || !strings.Contains(string(b), `"kid_safe":true`) {
		t.Fatalf("owner kid_safe toggle: %d %s", st, b)
	}
	st, b = do(kidCookie, "GET", "/api/v1/player/iptv/channels", "")
	var kidList []map[string]any
	_ = json.Unmarshal(b, &kidList)
	if st != http.StatusOK || len(kidList) != 1 || kidList[0]["name"] != "Toon Time" {
		t.Fatalf("kid should see exactly Toon Time: %d %s", st, b)
	}
	st, b = do(kidCookie, "GET", "/api/v1/player/iptv/guide?hours=3", "")
	var guide struct {
		Hours    int              `json:"hours"`
		Channels []map[string]any `json:"channels"`
	}
	_ = json.Unmarshal(b, &guide)
	if st != http.StatusOK || guide.Hours != 3 || len(guide.Channels) != 1 {
		t.Fatalf("kid guide: %d %s", st, b)
	}

	// Favorites: owner stars a channel; it sorts first and ?favorites=1 narrows to starred channels.
	if st, b = do(memberCookie, "PATCH", fmt.Sprintf("/api/v1/iptv/channels/%d", toonID), `{"is_favorite":true}`); st != http.StatusForbidden {
		t.Fatalf("member must not toggle favorites: %d %s", st, b)
	}
	if st, b = do(ownerCookie, "PATCH", fmt.Sprintf("/api/v1/iptv/channels/%d", toonID), `{"is_favorite":true}`); st != http.StatusOK || !strings.Contains(string(b), `"is_favorite":true`) {
		t.Fatalf("owner favorite toggle: %d %s", st, b)
	}
	st, b = do(memberCookie, "GET", "/api/v1/player/iptv/channels", "")
	var favSorted []map[string]any
	_ = json.Unmarshal(b, &favSorted)
	if st != http.StatusOK || len(favSorted) != 2 || int64(favSorted[0]["id"].(float64)) != toonID {
		t.Fatalf("favorite must sort first: %d %s", st, b)
	}
	st, b = do(memberCookie, "GET", "/api/v1/player/iptv/channels?favorites=1", "")
	var favOnly []map[string]any
	_ = json.Unmarshal(b, &favOnly)
	if st != http.StatusOK || len(favOnly) != 1 || favOnly[0]["name"] != "Toon Time" {
		t.Fatalf("favorites filter: %d %s", st, b)
	}

	// Kids cannot widen visibility with ?all=1.
	if _, b = do(kidCookie, "GET", "/api/v1/player/iptv/channels?all=1", ""); strings.Contains(string(b), "News 24") {
		t.Fatalf("kid must not see non-kid-safe channels via all=1: %s", b)
	}

	// EPG upload (plain XML) and management routes.
	xmltv := `<tv><channel id="toons"><display-name>Toon Time</display-name></channel></tv>`
	eb, _ := json.Marshal(map[string]any{"name": "Guide", "content": xmltv})
	if st, b = do(ownerCookie, "POST", "/api/v1/iptv/epg", string(eb)); st != http.StatusCreated {
		t.Fatalf("epg create: %d %s", st, b)
	}
	if st, b = do(ownerCookie, "PATCH", "/api/v1/iptv/epg/1", `{"name":"Guide 2","url":""}`); st != http.StatusOK || !strings.Contains(string(b), "Guide 2") {
		t.Fatalf("epg patch: %d %s", st, b)
	}
	if st, b = do(ownerCookie, "POST", "/api/v1/iptv/epg/1/sync", ""); st != http.StatusOK {
		t.Fatalf("epg sync: %d %s", st, b)
	}
	if st, _ = do(ownerCookie, "DELETE", "/api/v1/iptv/epg/1", ""); st != http.StatusOK {
		t.Fatalf("epg delete: %d", st)
	}
	if st, _ = do(ownerCookie, "DELETE", "/api/v1/iptv/epg/1", ""); st != http.StatusNotFound {
		t.Fatalf("epg double delete: expected 404, got %d", st)
	}
	if st, _ = do(ownerCookie, "POST", fmt.Sprintf("/api/v1/iptv/playlists/%d/sync", created.Playlist.ID), ""); st != http.StatusOK {
		t.Fatalf("playlist resync: %d", st)
	}
	if st, _ = do(ownerCookie, "DELETE", fmt.Sprintf("/api/v1/iptv/playlists/%d", created.Playlist.ID), ""); st != http.StatusOK {
		t.Fatalf("playlist delete: %d", st)
	}
	if st, b = do(memberCookie, "GET", "/api/v1/player/iptv/channels", ""); strings.TrimSpace(string(b)) != "[]" {
		t.Fatalf("channels should be gone after delete: %d %s", st, b)
	}
}

func TestIPTVUploadBodyCapAboveDefault(t *testing.T) {
	_, ts := newTestServer(t)
	resp, err := ts.Client().Post(ts.URL+"/api/v1/auth/setup", "application/json", strings.NewReader(`{"setup_token":"api-tests-setup-token","username":"admin","password":"OwnerPassword1!"}`))
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("setup failed: %v", err)
	}
	cookie := resp.Cookies()[0]
	resp.Body.Close()

	// ~2 MiB playlist exceeds the 1 MiB default JSON cap but is accepted by the IPTV upload route.
	var sb strings.Builder
	sb.WriteString("#EXTM3U\n")
	for i := 0; sb.Len() < 2<<20; i++ {
		fmt.Fprintf(&sb, "#EXTINF:-1 group-title=\"Bulk\",Channel %d\nhttp://tv.example/live/%d.ts\n", i, i)
	}
	body, _ := json.Marshal(map[string]any{"name": "Bulk", "content": sb.String()})
	req, _ := http.NewRequest("POST", ts.URL+"/api/v1/iptv/playlists", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(cookie)
	r, err := ts.Client().Do(req)
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	defer r.Body.Close()
	if r.StatusCode != http.StatusCreated {
		b, _ := io.ReadAll(r.Body)
		t.Fatalf("large upload: expected 201, got %d %s", r.StatusCode, b)
	}
}
