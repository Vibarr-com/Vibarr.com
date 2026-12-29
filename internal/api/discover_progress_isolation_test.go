package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
)

func TestKidEmptyAllowlistShortCircuitsDiscoverWithoutUpstreamCall(t *testing.T) {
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
	// Nil out metadata client so any upstream lookup attempt fails immediately without network access.
	srv.meta = nil

	ctx := context.Background()
	if _, err := authSvc.CreateOwner(ctx, "owner1", "StrongPass123!"); err != nil {
		t.Fatal(err)
	}
	kid, err := authSvc.CreateHouseholdUser(ctx, auth.CreateUserInput{
		Username: "kiddo",
		Password: "KidPassword123!",
		Role:     "kid",
	})
	if err != nil {
		t.Fatal(err)
	}
	kidTok, err := authSvc.CreateSession(ctx, kid.ID)
	if err != nil {
		t.Fatal(err)
	}

	paths := []string{
		"/api/v1/discover/smart-hunt",
		"/api/v1/discover/trending",
		"/api/v1/discover/movies",
		"/api/v1/discover/tv",
		"/api/v1/discover/search?q=Dune",
	}
	for _, path := range paths {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: kidTok})
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		body := strings.TrimSpace(rec.Body.String())
		if rec.Code != http.StatusOK {
			t.Errorf("kid GET %s = %d %s, want 200", path, rec.Code, body)
			continue
		}
		var payload struct {
			Items   []any `json:"items"`
			HasMore bool  `json:"has_more"`
		}
		if err := json.Unmarshal([]byte(body), &payload); err != nil {
			t.Errorf("kid GET %s invalid JSON %q: %v", path, body, err)
			continue
		}
		if payload.Items == nil || len(payload.Items) != 0 || payload.HasMore {
			t.Errorf("kid GET %s = %s, want empty non-nil items with has_more=false", path, body)
		}
	}
}

func TestLocalBypassWatchProgressIsolation(t *testing.T) {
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
	if _, err := authSvc.CreateOwner(ctx, "owner1", "StrongPass123!"); err != nil {
		t.Fatal(err)
	}
	srv.setAuthMode("local_bypass")

	// Read endpoints return clean empty state for local_bypass; mutating progress endpoints stay 403.
	cwReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9705/api/v1/player/continue-watching", nil)
	cwReq.RemoteAddr = "192.168.1.50:41234"
	cwRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(cwRec, cwReq)
	if cwRec.Code != http.StatusOK || strings.TrimSpace(cwRec.Body.String()) != `{"items":[]}` {
		t.Fatalf("local_bypass continue-watching = %d %s, want 200 {\"items\":[]}", cwRec.Code, cwRec.Body.String())
	}

	getReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9705/api/v1/player/progress?path=movies/test.mkv", nil)
	getReq.RemoteAddr = "192.168.1.50:41234"
	getRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK || !strings.Contains(getRec.Body.String(), `"position_s":0`) {
		t.Fatalf("local_bypass get progress = %d %s, want 200 zero progress", getRec.Code, getRec.Body.String())
	}

	// Direct LAN local_bypass resolves to the Owner account so progress reads and writes follow normal file checks (404 for nonexistent path, not 403).
	putReq := httptest.NewRequest(http.MethodPut, "http://127.0.0.1:9705/api/v1/player/progress", strings.NewReader(`{"path":"movies/test.mkv","position_s":60,"duration_s":3600}`))
	putReq.RemoteAddr = "192.168.1.50:41234"
	putReq.Header.Set("Content-Type", "application/json")
	putRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(putRec, putReq)
	if putRec.Code != http.StatusNotFound {
		t.Fatalf("local_bypass PUT nonexistent progress = %d, want 404", putRec.Code)
	}
}
