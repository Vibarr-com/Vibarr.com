package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
)

func TestThemeMusicOnlineDefaultsOnAndCanBeDisabled(t *testing.T) {
	srv := newInternalTestServer(t)
	ctx := context.Background()

	owner, err := srv.auth.CreateOwner(ctx, "owner", "StrongPass123!")
	if err != nil {
		t.Fatalf("CreateOwner: %v", err)
	}
	tok, err := srv.auth.CreateSession(ctx, owner.ID)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// 1. Default setting is true (theme previews work out of the box).
	if !srv.themeMusicOnlineEnabled(ctx) {
		t.Fatalf("expected themeMusicOnlineEnabled to default to true")
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/settings", nil)
	req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: tok})
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/settings = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode settings: %v", err)
	}
	if v, ok := got["theme_music_online"].(bool); !ok || !v {
		t.Fatalf("GET /api/v1/settings theme_music_online = %#v, want true", got["theme_music_online"])
	}

	// 2. Owner can turn off online theme lookups via PATCH /api/v1/settings.
	patchReq := httptest.NewRequest(http.MethodPatch, "/api/v1/settings", bytes.NewBufferString(`{"theme_music_online":false}`))
	patchReq.Header.Set("Content-Type", "application/json")
	patchReq.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: tok})
	patchRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(patchRec, patchReq)
	if patchRec.Code != http.StatusOK {
		t.Fatalf("PATCH /api/v1/settings = %d, want 200: %s", patchRec.Code, patchRec.Body.String())
	}
	if srv.themeMusicOnlineEnabled(ctx) {
		t.Fatalf("expected themeMusicOnlineEnabled to be false after disabling")
	}

	// 3. streamThemePreview must immediately return 404 without contacting upstream when disabled.
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/player/theme-audio?title_id=1", nil)
	srv.streamThemePreview(rec2, req2, "Inception", "movie")
	if rec2.Code != http.StatusNotFound {
		t.Fatalf("streamThemePreview while disabled = %d, want 404", rec2.Code)
	}
}
