package api_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/vibarr/vibarr/internal/api"
	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
)

func TestAdminAPIKeyBlockedFromBackupAndExchangeMutations(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{Host: "127.0.0.1", Port: 9705, ConfigDir: dir}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	authSvc := auth.NewService(dbm, 168)
	bus := events.NewBus(dbm)
	queue := jobs.NewQueue(dbm)
	srv := api.NewServer(cfg, dbm, authSvc, bus, queue)

	ctx := context.Background()
	owner, err := authSvc.CreateOwner(ctx, "owner", "ownerpass123")
	if err != nil {
		t.Fatal(err)
	}
	_, rawKey, err := authSvc.CreateAPIKey(ctx, owner.ID, "admin-key", []string{auth.ScopeAdmin})
	if err != nil {
		t.Fatal(err)
	}

	// Confirm the admin API key authenticates as owner on normal owner routes.
	checkReq := httptest.NewRequest(http.MethodGet, "/api/v1/settings", nil)
	checkReq.Header.Set("X-Api-Key", rawKey)
	checkRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(checkRec, checkReq)
	if checkRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/settings with admin API key: got %d, want 200", checkRec.Code)
	}

	endpoints := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/api/v1/system/backups/export", `{"passphrase":"correct-horse-battery-staple"}`},
		{http.MethodPost, "/api/v1/system/backups/export-link", `{"passphrase":"correct-horse-battery-staple"}`},
		{http.MethodPost, "/api/v1/system/backups/verify", `{}`},
		{http.MethodPost, "/api/v1/system/backups/restore", `{}`},
		{http.MethodPost, "/api/v1/exchange/passes", `{"label":"test"}`},
		{http.MethodPost, "/api/v1/exchange/connect", `{"pass":"invalid"}`},
		{http.MethodPatch, "/api/v1/exchange/peers/1", `{"allow_private_net":true}`},
		{http.MethodPost, "/api/v1/exchange/peers/1/approve-mutual", `{}`},
	}

	for _, ep := range endpoints {
		req := httptest.NewRequest(ep.method, ep.path, bytes.NewBufferString(ep.body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Api-Key", rawKey)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s %s with admin API key: got %d, want 403 (body=%s)", ep.method, ep.path, rec.Code, rec.Body.String())
		}
	}
}

func TestSettingsNonStringDirsReturn400(t *testing.T) {
	srv, _, _, ownerCookie, _ := setupBackupVPNServer(t)

	for _, payload := range []string{`{"media_dir":5}`, `{"staging_dir":123}`} {
		req := httptest.NewRequest(http.MethodPatch, "/api/v1/settings", bytes.NewBufferString(payload))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(ownerCookie)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("PATCH /api/v1/settings %s: got %d, want 400 (body=%s)", payload, rec.Code, rec.Body.String())
		}
	}
}

func TestScannerScanRejectsMalformedJSON(t *testing.T) {
	srv, _, _, ownerCookie, _ := setupBackupVPNServer(t)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/scanner/scan", bytes.NewBufferString(`{"root_id":`))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(ownerCookie)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /api/v1/scanner/scan with malformed JSON: got %d, want 400 (body=%s)", rec.Code, rec.Body.String())
	}
}
