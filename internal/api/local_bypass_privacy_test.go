package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
)

func TestLocalBypassDashboardAndBlacklistIsolation(t *testing.T) {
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

	now := time.Now().UTC().Format(time.RFC3339Nano)
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		// Legacy pre-migration pending request with user_id = 0.
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO requests (user_id, requested_by, media_type, tmdb_id, title, year, status, notes, created_at, updated_at) "+
				"VALUES (0, 'old_member', 'movie', 603, 'The Matrix', 1999, 'pending', '', ?, ?)",
			now, now,
		); err != nil {
			return err
		}
		// Personal blacklist entry with the same stand-in username string, plus a global entry.
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO media_blacklist (scope, username, tmdb_id, media_type, title, year, created_at) "+
				"VALUES ('personal', 'local-lan', 550, 'movie', 'Secret Personal Hide', 1999, ?)",
			now,
		); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx,
			"INSERT INTO media_blacklist (scope, username, tmdb_id, media_type, title, year, created_at) "+
				"VALUES ('global', 'owner1', 680, 'movie', 'Household Global Hide', 1994, ?)",
			now,
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Dashboard summary must report pending_mine = 0 for local_bypass, never counting user_id=0 rows.
	dashReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9705/api/v1/dashboard/summary", nil)
	dashReq.RemoteAddr = "192.168.1.50:41234"
	dashRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(dashRec, dashReq)
	if dashRec.Code != http.StatusOK {
		t.Fatalf("dashboard summary status = %d: %s", dashRec.Code, dashRec.Body.String())
	}
	var sum DashboardSummary
	if err := json.Unmarshal(dashRec.Body.Bytes(), &sum); err != nil {
		t.Fatal(err)
	}
	if sum.Requests.PendingMine != 0 {
		t.Fatalf("local_bypass dashboard pending_mine = %d, want 0 (leaked legacy user_id=0 requests)", sum.Requests.PendingMine)
	}

	// 2. Blacklist personal scope must be empty for local_bypass; default scope must only return global entries.
	pReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9705/api/v1/blacklist?scope=personal", nil)
	pReq.RemoteAddr = "192.168.1.50:41234"
	pRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(pRec, pReq)
	if pRec.Code != http.StatusOK || strings.TrimSpace(pRec.Body.String()) != "[]" {
		t.Fatalf("local_bypass personal blacklist = %d %s, want 200 []", pRec.Code, pRec.Body.String())
	}

	allReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9705/api/v1/blacklist", nil)
	allReq.RemoteAddr = "192.168.1.50:41234"
	allRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(allRec, allReq)
	if allRec.Code != http.StatusOK {
		t.Fatalf("local_bypass blacklist status = %d: %s", allRec.Code, allRec.Body.String())
	}
	if strings.Contains(allRec.Body.String(), "Secret Personal Hide") {
		t.Fatalf("local_bypass blacklist leaked personal entry: %s", allRec.Body.String())
	}
	if !strings.Contains(allRec.Body.String(), "Household Global Hide") {
		t.Fatalf("local_bypass blacklist missing expected global entry: %s", allRec.Body.String())
	}
}
