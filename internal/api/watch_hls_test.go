package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestAppendSignedTokenToHLSPlaylist(t *testing.T) {
	in := strings.Join([]string{
		"#EXTM3U",
		"#EXT-X-VERSION:7",
		`#EXT-X-MAP:URI="init.mp4"`,
		"#EXTINF:4.000,",
		"seg_00000.m4s",
		"#EXTINF:4.000,",
		"seg_00001.ts",
		"../evil.mp4",
		"#EXT-X-ENDLIST",
	}, "\n")
	out := string(appendSignedTokenToHLSPlaylist([]byte(in), "vbrws1.abc.def"))
	if !strings.Contains(out, `#EXT-X-MAP:URI="init.mp4?st=vbrws1.abc.def"`) {
		t.Fatalf("expected signed init.mp4 URI, got:\n%s", out)
	}
	if !strings.Contains(out, "seg_00000.m4s?st=vbrws1.abc.def") || !strings.Contains(out, "seg_00001.ts?st=vbrws1.abc.def") {
		t.Fatalf("expected signed segment URIs, got:\n%s", out)
	}
	if strings.Contains(out, "../evil.mp4?st=") {
		t.Fatalf("unsafe path must never receive a signed token:\n%s", out)
	}
}

func TestWatchV1HLSAuthAndCapabilities(t *testing.T) {
	srv := newPairingTestServer(t)
	t.Cleanup(func() { srv.ShutdownLiveTranscodes() })

	// Create owner account and pair an iOS watch device via Connect QR flow.
	setupReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:9705/api/v1/auth/setup", strings.NewReader(`{"setup_token":"api-tests-setup-token","username":"admin","password":"TestPassword!2026"}`))
	setupReq.RemoteAddr = "127.0.0.1:12345"
	setupReq.Header.Set("Content-Type", "application/json")
	setupRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(setupRec, setupReq)
	if setupRec.Code != http.StatusCreated {
		t.Fatalf("setup: %d %s", setupRec.Code, setupRec.Body.String())
	}
	loginReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"username":"admin","password":"TestPassword!2026"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK || len(loginRec.Result().Cookies()) == 0 {
		t.Fatalf("login: %d %s", loginRec.Code, loginRec.Body.String())
	}
	ownerCookie := loginRec.Result().Cookies()[0]

	qrReq := httptest.NewRequest(http.MethodPost, "/api/v1/connect/qr", strings.NewReader(`{"device_name":"iPhone 18 Pro","platform":"ios"}`))
	qrReq.Header.Set("Content-Type", "application/json")
	qrReq.AddCookie(ownerCookie)
	qrRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(qrRec, qrReq)
	if qrRec.Code != http.StatusOK && qrRec.Code != http.StatusCreated {
		t.Fatalf("create qr: %d %s", qrRec.Code, qrRec.Body.String())
	}
	var qr struct {
		Token string `json:"token"`
		Code  string `json:"code"`
	}
	_ = json.Unmarshal(qrRec.Body.Bytes(), &qr)
	pairCode := qr.Token
	if pairCode == "" {
		pairCode = qr.Code
	}
	exReq := httptest.NewRequest(http.MethodPost, "/api/v1/connect/v1/redeem", strings.NewReader(`{"token":"`+pairCode+`","code":"`+pairCode+`","device_name":"iPhone 18 Pro","platform":"ios"}`))
	exReq.Header.Set("Content-Type", "application/json")
	exRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(exRec, exReq)
	if exRec.Code != http.StatusOK && exRec.Code != http.StatusCreated {
		t.Fatalf("pair device: %d %s", exRec.Code, exRec.Body.String())
	}
	var paired struct {
		Token  string `json:"device_token"`
		Device struct {
			ID     int64 `json:"id"`
			UserID int64 `json:"user_id"`
		} `json:"device"`
	}
	if err := json.Unmarshal(exRec.Body.Bytes(), &paired); err != nil || paired.Token == "" {
		t.Fatalf("parse paired device: %v %s", err, exRec.Body.String())
	}

	// 1. /api/v1/watch/v1/info advertises play_info capability.
	infoReq := httptest.NewRequest(http.MethodGet, "/api/v1/watch/v1/info", nil)
	infoReq.Header.Set("Authorization", "Bearer "+paired.Token)
	infoRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(infoRec, infoReq)
	if infoRec.Code != http.StatusOK {
		t.Fatalf("watch info: %d %s", infoRec.Code, infoRec.Body.String())
	}
	var info struct {
		Capabilities map[string]bool `json:"capabilities"`
	}
	if err := json.Unmarshal(infoRec.Body.Bytes(), &info); err != nil {
		t.Fatalf("parse watch info: %v", err)
	}
	if !info.Capabilities["play_info"] {
		t.Fatalf("expected play_info capability=true, got %+v", info.Capabilities)
	}

	// 2. Unsigned HLS playlist request must be rejected with 401.
	unauthRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(unauthRec, httptest.NewRequest(http.MethodGet, "/api/v1/watch/v1/hls/sess123/index.m3u8", nil))
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", unauthRec.Code)
	}

	// 3. Signed HLS token bound to session "sess123" passes auth for "sess123" (404 absent session)
	//    and is rejected with 401 for a different session "sess999".
	tok, err := srv.signWatchClaims(context.Background(), watchSignedClaims{
		DeviceID: paired.Device.ID,
		UserID:   paired.Device.UserID,
		Item:     "sess123",
		Kind:     watchKindHLS,
		Exp:      time.Now().Add(time.Hour).Unix(),
	})
	if err != nil {
		t.Fatalf("signWatchClaims: %v", err)
	}
	okRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(okRec, httptest.NewRequest(http.MethodGet, "/api/v1/watch/v1/hls/sess123/index.m3u8?st="+tok, nil))
	if okRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 (auth passed, session absent) for matching session, got %d %s", okRec.Code, okRec.Body.String())
	}
	wrongRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(wrongRec, httptest.NewRequest(http.MethodGet, "/api/v1/watch/v1/hls/sess999/index.m3u8?st="+tok, nil))
	if wrongRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for mismatched session id, got %d %s", wrongRec.Code, wrongRec.Body.String())
	}

	// 4. Invalid segment name is rejected with 400 even with valid token.
	badSegRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(badSegRec, httptest.NewRequest(http.MethodGet, "/api/v1/watch/v1/hls/sess123/evil.txt?st="+tok, nil))
	if badSegRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid segment name, got %d %s", badSegRec.Code, badSegRec.Body.String())
	}

	// 5. Oversized item ID (>128 chars) is rejected with 400 across watch v1 routes.
	longID := strings.Repeat("a", maxWatchItemIDLen+1)
	for _, u := range []string{
		"/api/v1/watch/v1/stream?item=" + longID,
		"/api/v1/watch/v1/subtitle?item=" + longID + "&sub=0",
		"/api/v1/watch/v1/play-info?item=" + longID,
	} {
		req := httptest.NewRequest(http.MethodGet, u, nil)
		req.Header.Set("Authorization", "Bearer "+paired.Token)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for oversized item id on %s, got %d %s", u, rec.Code, rec.Body.String())
		}
	}

	// 6. Missing watch item on /stream must not burn a stream session slot.
	missReq := httptest.NewRequest(http.MethodGet, "/api/v1/watch/v1/stream?item=nonexistent123", nil)
	missReq.Header.Set("Authorization", "Bearer "+paired.Token)
	missRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(missRec, missReq)
	if missRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing stream item, got %d %s", missRec.Code, missRec.Body.String())
	}
	srv.watchSessions.mu.Lock()
	active := len(srv.watchSessions.m)
	srv.watchSessions.mu.Unlock()
	if active != 0 {
		t.Fatalf("expected 0 active watch streams after 404 item lookup, got %d", active)
	}

	// 7. Player stream path-traversal error must not leak internal server directory paths.
	travReq := httptest.NewRequest(http.MethodGet, "/api/v1/player/stream?path=../../etc/passwd.mp4", nil)
	travReq.AddCookie(ownerCookie)
	travRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(travRec, travReq)
	if travRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for path traversal, got %d %s", travRec.Code, travRec.Body.String())
	}
	if strings.Contains(travRec.Body.String(), "/var/") || strings.Contains(travRec.Body.String(), "/tmp/") || strings.Contains(travRec.Body.String(), "TestWatchV1") {
		t.Fatalf("expected sanitized forbidden message without server path, got %s", travRec.Body.String())
	}
}
