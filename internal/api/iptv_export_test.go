package api_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
)

func TestIPTVFailoverAndCleanedExportsAPI(t *testing.T) {
	h := newExchangeHarness(t, "iptvowner", "OwnerPass123!")

	// Create a non-owner member to verify strict owner-only guards.
	resp, _ := h.doJSON(t, h.ownerCookie, http.MethodPost, "/api/v1/users", map[string]any{
		"username": "iptvmember", "password": "MemberPass123!", "role": "member",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create member = %d", resp.StatusCode)
	}
	mLogin, _ := h.doJSON(t, nil, http.MethodPost, "/api/v1/auth/login", map[string]any{
		"username": "iptvmember", "password": "MemberPass123!",
	})
	var memCookie *http.Cookie
	for _, c := range mLogin.Cookies() {
		if c.Name == auth.SessionCookieName {
			memCookie = c
		}
	}

	// Primary upstream fails 503; backup upstream serves HLS playlist + segment.
	primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer primarySrv.Close()

	backupSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "seg1.ts") {
			w.Header().Set("Content-Type", "video/mp2t")
			_, _ = w.Write([]byte("SEG1_MEDIA_PAYLOAD"))
			return
		}
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		_, _ = w.Write([]byte("#EXTM3U\n#EXTINF:6.0,\nseg1.ts\n"))
	}))
	defer backupSrv.Close()

	m3u := "#EXTM3U\n" +
		`#EXTINF:-1 tvg-id="news.hd" group-title="News",News Primary` + "\n" +
		primarySrv.URL + "/live/provider_secret_primary/news.m3u8\n" +
		`#EXTINF:-1 tvg-id="news.hd" group-title="News",News Backup` + "\n" +
		backupSrv.URL + "/live/provider_secret_backup/news.m3u8\n"

	// Owner creates playlist (auto-syncs uploaded content).
	resp, raw := h.doJSON(t, h.ownerCookie, http.MethodPost, "/api/v1/iptv/playlists", map[string]any{
		"name":    "Dual Lineup",
		"content": m3u,
	})
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		t.Fatalf("create playlist = %d: %s", resp.StatusCode, string(raw))
	}
	var pl struct {
		Playlist struct {
			ID int64 `json:"id"`
		} `json:"playlist"`
	}
	_ = json.Unmarshal(raw, &pl)
	resp, raw = h.doJSON(t, h.ownerCookie, http.MethodPost, fmt.Sprintf("/api/v1/iptv/playlists/%d/sync", pl.Playlist.ID), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("sync playlist = %d: %s", resp.StatusCode, string(raw))
	}

	// Non-owner cannot view failover suggestions or mint export tokens.
	resp, _ = h.doJSON(t, memCookie, http.MethodGet, "/api/v1/iptv/logical/suggestions", nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("member suggestions = %d, want 403", resp.StatusCode)
	}
	resp, _ = h.doJSON(t, memCookie, http.MethodPost, "/api/v1/iptv/export/tokens", map[string]any{"name": "Sneaky"})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("member create export token = %d, want 403", resp.StatusCode)
	}

	// Owner fetches auto-suggestions and creates logical failover channel.
	resp, raw = h.doJSON(t, h.ownerCookie, http.MethodGet, "/api/v1/iptv/logical/suggestions", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("owner suggestions = %d: %s", resp.StatusCode, string(raw))
	}
	var sugs []struct {
		TvgID   string `json:"tvg_id"`
		Sources []struct {
			ChannelID int64 `json:"channel_id"`
		} `json:"sources"`
	}
	if err := json.Unmarshal(raw, &sugs); err != nil || len(sugs) != 1 || len(sugs[0].Sources) != 2 {
		t.Fatalf("expected 1 suggestion with 2 sources, got %s err=%v", string(raw), err)
	}

	resp, raw = h.doJSON(t, h.ownerCookie, http.MethodPost, "/api/v1/iptv/logical", map[string]any{
		"name":           "News HD",
		"channel_number": 42,
		"group_title":    "News",
		"tvg_id":         "news.hd",
		"source_ids":     []int64{sugs[0].Sources[0].ChannelID, sugs[0].Sources[1].ChannelID},
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create logical = %d: %s", resp.StatusCode, string(raw))
	}
	var lc struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(raw, &lc)

	// Owner mints revocable export token.
	resp, raw = h.doJSON(t, h.ownerCookie, http.MethodPost, "/api/v1/iptv/export/tokens", map[string]any{
		"name": "Living Room TV",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create export token = %d: %s", resp.StatusCode, string(raw))
	}
	var createdTok struct {
		Token struct {
			ID int64 `json:"id"`
		} `json:"token"`
		RawToken    string `json:"raw_token"`
		PlaylistURL string `json:"playlist_url"`
		GuideURL    string `json:"guide_url"`
	}
	if err := json.Unmarshal(raw, &createdTok); err != nil || createdTok.RawToken == "" {
		t.Fatalf("decode export token: %s err=%v", string(raw), err)
	}

	// Unauthenticated export fails 401.
	unauthResp, err := http.Get(h.ts.URL + "/api/v1/iptv/export/playlist.m3u")
	if err != nil {
		t.Fatal(err)
	}
	unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated export = %d, want 401", unauthResp.StatusCode)
	}

	// Exported M3U contains Vibarr logical proxy URL and ZERO upstream provider secrets.
	plResp, err := http.Get(h.ts.URL + "/api/v1/iptv/export/playlist.m3u?token=" + createdTok.RawToken)
	if err != nil {
		t.Fatal(err)
	}
	plBody, _ := io.ReadAll(plResp.Body)
	plResp.Body.Close()
	if plResp.StatusCode != http.StatusOK {
		t.Fatalf("export playlist = %d: %s", plResp.StatusCode, string(plBody))
	}
	if strings.Contains(string(plBody), "provider_secret_primary") || strings.Contains(string(plBody), "provider_secret_backup") {
		t.Fatalf("exported M3U leaked upstream provider credentials: %s", string(plBody))
	}
	wantLogicalPath := fmt.Sprintf("/api/v1/iptv/export/stream/logical/%d?token=%s", lc.ID, createdTok.RawToken)
	if !strings.Contains(string(plBody), wantLogicalPath) {
		t.Fatalf("exported M3U missing logical proxy path %q: %s", wantLogicalPath, string(plBody))
	}

	// Exported XMLTV contains logical channel.
	guideResp, err := http.Get(h.ts.URL + "/api/v1/iptv/export/guide.xml?token=" + createdTok.RawToken)
	if err != nil {
		t.Fatal(err)
	}
	guideBody, _ := io.ReadAll(guideResp.Body)
	guideResp.Body.Close()
	if guideResp.StatusCode != http.StatusOK || !strings.Contains(string(guideBody), `<channel id="news.hd">`) {
		t.Fatalf("export guide = %d: %s", guideResp.StatusCode, string(guideBody))
	}

	// Streaming the exported logical channel fails over from 503 primary -> backup HLS,
	// rewrites segment URI with both logical ID and token, and serves the segment cleanly!
	streamResp, err := http.Get(h.ts.URL + wantLogicalPath)
	if err != nil {
		t.Fatal(err)
	}
	streamBody, _ := io.ReadAll(streamResp.Body)
	streamResp.Body.Close()
	if streamResp.StatusCode != http.StatusOK {
		t.Fatalf("export logical stream = %d: %s", streamResp.StatusCode, string(streamBody))
	}
	var segLine string
	for _, line := range strings.Split(string(streamBody), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, fmt.Sprintf("%d?seg=", lc.ID)) {
			segLine = line
			break
		}
	}
	if segLine == "" || !strings.Contains(segLine, "&token=") {
		t.Fatalf("rewritten export HLS missing logical segment URI with token: %s", string(streamBody))
	}
	segResp, err := http.Get(h.ts.URL + "/api/v1/iptv/export/stream/logical/" + segLine)
	if err != nil {
		t.Fatal(err)
	}
	segBody, _ := io.ReadAll(segResp.Body)
	segResp.Body.Close()
	if segResp.StatusCode != http.StatusOK || string(segBody) != "SEG1_MEDIA_PAYLOAD" {
		t.Fatalf("export HLS segment = %d body=%q", segResp.StatusCode, string(segBody))
	}

	// Revoke token -> immediate 401 on playlist & stream.
	resp, _ = h.doJSON(t, h.ownerCookie, http.MethodDelete, fmt.Sprintf("/api/v1/iptv/export/tokens/%d", createdTok.Token.ID), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("revoke export token = %d", resp.StatusCode)
	}
	revResp, err := http.Get(h.ts.URL + wantLogicalPath)
	if err != nil {
		t.Fatal(err)
	}
	revResp.Body.Close()
	if revResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked token stream = %d, want 401", revResp.StatusCode)
	}
}
