package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
)

func TestCastTokenRevokedOnLogoutAndPasswordChange(t *testing.T) {
	cfgDir := t.TempDir()
	mediaDir := t.TempDir()
	videoRel := "Movies/Sample.mp4"
	videoAbs := filepath.Join(mediaDir, videoRel)
	if err := os.MkdirAll(filepath.Dir(videoAbs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(videoAbs, []byte("0000ftypisom0000"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := config.Load("127.0.0.1", 9705, cfgDir)
	if err != nil {
		t.Fatal(err)
	}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	authSvc := auth.NewService(dbm, 168)
	srv := NewServer(cfg, dbm, authSvc, events.NewBus(dbm), jobs.NewQueue(dbm))
	h := srv.Handler()
	ctx := context.Background()

	owner, err := authSvc.CreateOwner(ctx, "owner", "StrongPass123!")
	if err != nil {
		t.Fatal(err)
	}
	tok1, err := authSvc.CreateSession(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	cookie1 := &http.Cookie{Name: auth.SessionCookieName, Value: tok1}

	// Configure media_dir.
	patchBody, _ := json.Marshal(map[string]any{"media_dir": mediaDir})
	pReq := httptest.NewRequest(http.MethodPatch, "http://127.0.0.1:9705/api/v1/settings", bytes.NewReader(patchBody))
	pReq.Header.Set("Content-Type", "application/json")
	pReq.AddCookie(cookie1)
	pRec := httptest.NewRecorder()
	h.ServeHTTP(pRec, pReq)
	if pRec.Code != http.StatusOK {
		t.Fatalf("PATCH media_dir = %d %s", pRec.Code, pRec.Body.String())
	}

	mintCast := func(c *http.Cookie) string {
		t.Helper()
		b, _ := json.Marshal(map[string]any{"path": videoRel})
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:9705/api/v1/player/cast-token", bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(c)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("create cast token = %d %s", rec.Code, rec.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		u, _ := out["stream_url"].(string)
		if u == "" {
			t.Fatalf("missing stream_url in %v", out)
		}
		return u
	}

	// 1. Cast link works while its minting session is active.
	streamURL1 := mintCast(cookie1)
	gRec := httptest.NewRecorder()
	h.ServeHTTP(gRec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9705"+streamURL1, nil))
	if gRec.Code != http.StatusOK {
		t.Fatalf("active session cast stream = %d %s, want 200", gRec.Code, gRec.Body.String())
	}

	// 2. Logging out that session immediately revokes the cast link.
	if err := authSvc.RevokeSession(ctx, tok1); err != nil {
		t.Fatal(err)
	}
	gRevoked := httptest.NewRecorder()
	h.ServeHTTP(gRevoked, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9705"+streamURL1, nil))
	if gRevoked.Code != http.StatusUnauthorized {
		t.Fatalf("cast stream after session logout = %d, want 401", gRevoked.Code)
	}

	// 3. Changing password from another session revokes other sessions and invalidates their cast links.
	tok2, err := authSvc.CreateSession(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	tok3, err := authSvc.CreateSession(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	streamURL2 := mintCast(&http.Cookie{Name: auth.SessionCookieName, Value: tok2})
	if _, _, err := authSvc.ChangePassword(ctx, owner.ID, "StrongPass123!", "NewerStrongPass456!", tok3); err != nil {
		t.Fatal(err)
	}
	gAfterPw := httptest.NewRecorder()
	h.ServeHTTP(gAfterPw, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9705"+streamURL2, nil))
	if gAfterPw.Code != http.StatusUnauthorized {
		t.Fatalf("cast stream after password change = %d, want 401", gAfterPw.Code)
	}
}
