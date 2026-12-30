package api_test

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
)

func TestPlayerCastTokenAirPlayChromecastSecurity(t *testing.T) {
	h := newExchangeHarness(t, "castowner", "OwnerPass123!")

	movieDir := filepath.Join(h.mediaDir, "Movies", "Interstellar (2014)")
	if err := os.MkdirAll(movieDir, 0o755); err != nil {
		t.Fatal(err)
	}
	mp4Bytes := []byte("MP4_CAST_STREAM_PAYLOAD_0123456789ABCDEF")
	if err := os.WriteFile(filepath.Join(movieDir, "Interstellar.mp4"), mp4Bytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(movieDir, "Interstellar.en.srt"), []byte("1\n00:00:01,000 --> 00:00:04,000\nDo not go gentle.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Create a regular member and a child account.
	resp, raw := h.doJSON(t, h.ownerCookie, http.MethodPost, "/api/v1/users", map[string]any{
		"username": "castmember", "password": "MemberPass123!", "role": "member",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create member = %d %s", resp.StatusCode, string(raw))
	}
	var member auth.HouseholdUser
	_ = json.Unmarshal(raw, &member)
	mLogin, _ := h.doJSON(t, nil, http.MethodPost, "/api/v1/auth/login", map[string]any{
		"username": "castmember", "password": "MemberPass123!",
	})
	var memCookie *http.Cookie
	for _, c := range mLogin.Cookies() {
		if c.Name == auth.SessionCookieName {
			memCookie = c
		}
	}

	resp, raw = h.doJSON(t, h.ownerCookie, http.MethodPost, "/api/v1/users", map[string]any{
		"username": "castchild", "password": "ChildPass123!", "role": "kid",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create child = %d %s", resp.StatusCode, string(raw))
	}
	cLogin, _ := h.doJSON(t, nil, http.MethodPost, "/api/v1/auth/login", map[string]any{
		"username": "castchild", "password": "ChildPass123!",
	})
	var childCookie *http.Cookie
	for _, c := range cLogin.Cookies() {
		if c.Name == auth.SessionCookieName {
			childCookie = c
		}
	}

	// 1. Child cannot mint a cast token for a non-allowlisted movie.
	resp, _ = h.doJSON(t, childCookie, http.MethodPost, "/api/v1/player/cast-token", map[string]any{
		"path": "Movies/Interstellar (2014)/Interstellar.mp4",
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("child non-allowlisted cast-token expected 403, got %d", resp.StatusCode)
	}

	// 2. Member mints a scoped cast token with subtitle.
	resp, raw = h.doJSON(t, memCookie, http.MethodPost, "/api/v1/player/cast-token", map[string]any{
		"path":      "Movies/Interstellar (2014)/Interstellar.mp4",
		"subtitle":  "Movies/Interstellar (2014)/Interstellar.en.srt",
		"offset_ms": 0,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("member cast-token failed: %d %s", resp.StatusCode, string(raw))
	}
	var tokResp struct {
		StreamURL   string `json:"stream_url"`
		SubtitleURL string `json:"subtitle_url"`
		ContentType string `json:"content_type"`
		Remuxed     bool   `json:"remuxed"`
	}
	if err := json.Unmarshal(raw, &tokResp); err != nil {
		t.Fatalf("decode cast-token: %v", err)
	}
	if tokResp.StreamURL == "" || tokResp.SubtitleURL == "" || tokResp.ContentType != "video/mp4" {
		t.Fatalf("unexpected cast token payload: %+v", tokResp)
	}

	// 3. Chromecast / AirPlay receiver fetches stream with Range & NO cookies -> succeeds with CORS & sandbox CSP.
	sReq, _ := http.NewRequest(http.MethodGet, h.ts.URL+tokResp.StreamURL, nil)
	sReq.Header.Set("Range", "bytes=0-15")
	sResp, err := http.DefaultClient.Do(sReq)
	if err != nil {
		t.Fatalf("cast stream request: %v", err)
	}
	bodyBytes, _ := io.ReadAll(sResp.Body)
	_ = sResp.Body.Close()
	if sResp.StatusCode != http.StatusPartialContent {
		t.Fatalf("cast range stream expected 206, got %d (%s)", sResp.StatusCode, string(bodyBytes))
	}
	if string(bodyBytes) != string(mp4Bytes[:16]) {
		t.Fatalf("cast range mismatch: got %q", string(bodyBytes))
	}
	if sResp.Header.Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("cast stream missing CORS * header")
	}
	if sResp.Header.Get("Content-Security-Policy") != "sandbox" {
		t.Fatalf("cast stream missing sandbox CSP")
	}

	// 4. Cast subtitle serves WebVTT with CORS * and NO cookies.
	subResp, err := http.Get(h.ts.URL + tokResp.SubtitleURL)
	if err != nil {
		t.Fatalf("cast subtitle request: %v", err)
	}
	subBody, _ := io.ReadAll(subResp.Body)
	_ = subResp.Body.Close()
	if subResp.StatusCode != http.StatusOK || !strings.Contains(string(subBody), "WEBVTT") || !strings.Contains(string(subBody), "Do not go gentle.") {
		t.Fatalf("cast subtitle unexpected: %d %q", subResp.StatusCode, string(subBody))
	}
	if subResp.Header.Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("cast subtitle missing CORS * header")
	}

	// 5. Tampered cast token fails 401.
	badResp, err := http.Get(h.ts.URL + tokResp.StreamURL + "tampered")
	if err != nil {
		t.Fatalf("tampered request: %v", err)
	}
	_ = badResp.Body.Close()
	if badResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("tampered cast token expected 401, got %d", badResp.StatusCode)
	}

	// 6. Disabling the member immediately invalidates their active cast token!
	disResp, _ := h.doJSON(t, h.ownerCookie, http.MethodPatch, "/api/v1/users/"+strconv.FormatInt(member.ID, 10), map[string]any{
		"disabled": true,
	})
	if disResp.StatusCode != http.StatusOK {
		t.Fatalf("disable member failed: %d", disResp.StatusCode)
	}
	revResp, err := http.Get(h.ts.URL + tokResp.StreamURL)
	if err != nil {
		t.Fatalf("post-disable cast stream: %v", err)
	}
	_ = revResp.Body.Close()
	if revResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("disabled user cast token expected 401, got %d", revResp.StatusCode)
	}
}
