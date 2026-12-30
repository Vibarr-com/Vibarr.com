package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/backup"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
)

func TestRestoreReloadsAuthModeAndHostingCachesImmediately(t *testing.T) {
	dir := t.TempDir()
	cfg, err := config.Load("127.0.0.1", 9705, dir)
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
	srv.SetBackupKDF(backup.KDFParams{Time: 1, MemoryKiB: 8 * 1024, Threads: 1, ChunkSize: 64 * 1024})
	ctx := context.Background()

	owner, err := authSvc.CreateOwner(ctx, "owner1", "StrongPass123!")
	if err != nil {
		t.Fatal(err)
	}
	tok, err := authSvc.CreateSession(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Export a clean backup while auth_mode is default ("login") and hosting has no custom trusted origins.
	pass := "Restore-Passphrase-2026!"
	expReq := httptest.NewRequest(http.MethodPost, "/api/v1/system/backups/export",
		bytes.NewBufferString(`{"passphrase":"`+pass+`","passphrase_confirm":"`+pass+`"}`))
	expReq.Header.Set("Content-Type", "application/json")
	expReq.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: tok})
	expRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(expRec, expReq)
	if expRec.Code != http.StatusOK {
		t.Fatalf("export backup: %d %s", expRec.Code, expRec.Body.String())
	}
	archiveBytes := append([]byte(nil), expRec.Body.Bytes()...)

	// 2. Switch live server to local_bypass and add a custom trusted origin after the backup.
	patchMode := httptest.NewRequest(http.MethodPatch, "/api/v1/settings",
		bytes.NewBufferString(`{"auth_mode":"local_bypass","auth_mode_confirm":"UNDERSTAND"}`))
	patchMode.Header.Set("Content-Type", "application/json")
	patchMode.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: tok})
	pmRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(pmRec, patchMode)
	if pmRec.Code != http.StatusOK {
		t.Fatalf("patch auth_mode: %d %s", pmRec.Code, pmRec.Body.String())
	}

	if err := srv.hosting.apply(HostingConfig{
		TrustedProxies: []string{"127.0.0.1"},
		TrustedOrigins: []string{"https://post-backup.example.com"},
	}); err != nil {
		t.Fatal(err)
	}

	// Sanity check: local_bypass currently allows unauthenticated LAN access.
	preBypass := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9705/api/v1/auth/me", nil)
	preBypass.RemoteAddr = "192.168.1.50:41234"
	preRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(preRec, preBypass)
	if preRec.Code != http.StatusOK {
		t.Fatalf("expected local_bypass active before restore, got %d", preRec.Code)
	}

	// 3. Restore the earlier backup (which had default login mode and no custom trusted origins).
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("passphrase", pass)
	_ = mw.WriteField("confirm", "RESTORE")
	fw, err := mw.CreateFormFile("file", "backup.vbrbak")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(fw, bytes.NewReader(archiveBytes)); err != nil {
		t.Fatal(err)
	}
	_ = mw.Close()

	rstReq := httptest.NewRequest(http.MethodPost, "/api/v1/system/backups/restore", &body)
	rstReq.Header.Set("Content-Type", mw.FormDataContentType())
	rstReq.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: tok})
	rstRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rstRec, rstReq)
	if rstRec.Code != http.StatusOK {
		t.Fatalf("restore backup: %d %s", rstRec.Code, rstRec.Body.String())
	}

	// 4. In-memory auth_mode must immediately revert to "login" so LAN bypass no longer authenticates.
	if got := srv.getAuthMode(); got != "login" {
		t.Fatalf("after restore, in-memory auth_mode = %q, want login", got)
	}
	postBypass := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
	postBypass.RemoteAddr = "192.168.1.50:41234"
	postRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(postRec, postBypass)
	if postRec.Code != http.StatusUnauthorized {
		t.Fatalf("after restoring login-mode backup, LAN bypass still returned %d: %s", postRec.Code, postRec.Body.String())
	}

	// 5. In-memory hosting trusted_origins must immediately revert to the backup's state (empty).
	hc := srv.hosting.getConfig()
	if len(hc.TrustedOrigins) != 0 {
		t.Fatalf("after restore, stale hosting trusted_origins remained in memory: %v", hc.TrustedOrigins)
	}
}

func TestMovieAndTVSyncRejectTrailingJSONObjects(t *testing.T) {
	dir := t.TempDir()
	cfg, err := config.Load("127.0.0.1", 9705, dir)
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
	ctx := context.Background()
	owner, err := authSvc.CreateOwner(ctx, "owner1", "StrongPass123!")
	if err != nil {
		t.Fatal(err)
	}
	tok, err := authSvc.CreateSession(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{"/api/v1/movies/1/sync", "/api/v1/tv/1/sync"} {
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewBufferString(`{"tmdb_id":603}{"tmdb_id":604}`))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: tok})
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("POST %s with trailing JSON object = %d %s, want 400", path, rec.Code, rec.Body.String())
		}
	}
}
