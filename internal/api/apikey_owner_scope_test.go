package api_test

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
)

func TestNonAdminOwnerAPIKeysCannotAccessOwnerPrivileges(t *testing.T) {
	srv, authSvc, dbm, ownerCookie, _, _, _ := setupMCPRBACServer(t)
	h := srv.Handler()
	ctx := context.Background()

	var ownerID int64
	if err := dbm.Main.QueryRowContext(ctx, "SELECT id FROM users WHERE role = 'owner' ORDER BY id ASC LIMIT 1").Scan(&ownerID); err != nil {
		t.Fatalf("lookup owner: %v", err)
	}
	_, readKey, err := authSvc.CreateAPIKey(ctx, ownerID, "Widget Read", []string{auth.ScopeRead})
	if err != nil {
		t.Fatalf("create read key: %v", err)
	}
	_, writeKey, err := authSvc.CreateAPIKey(ctx, ownerID, "Automation Write", []string{auth.ScopeRead, auth.ScopeWrite})
	if err != nil {
		t.Fatalf("create write key: %v", err)
	}
	_, adminKey, err := authSvc.CreateAPIKey(ctx, ownerID, "Full Admin", []string{auth.ScopeAdmin})
	if err != nil {
		t.Fatalf("create admin key: %v", err)
	}

	// Seed a tracked download with host paths/errors, a member request, and a member personal blacklist entry.
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO downloads (release_title, protocol, state, client_name, external_id, staging_path, final_path, last_error, created_at, updated_at)
			 VALUES ('Secret.Release.1080p', 'usenet', 'failed', 'LAN-SAB', 'ext-secret', '/srv/staging/secret', '/srv/media/secret.mkv', 'http://192.168.1.9:8080 failed', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO requests (requested_by, user_id, media_type, tmdb_id, title, year, status, notes, created_at, updated_at)
			 VALUES ('alice', 2, 'movie', 603, 'The Matrix', 1999, 'pending', 'private member note', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO media_blacklist (scope, username, tmdb_id, media_type, title, year, created_at)
			 VALUES ('personal', 'alice', 550, 'movie', 'Fight Club', 1999, '2026-01-01T00:00:00Z')`); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("seed data: %v", err)
	}
	var memberBLID int64
	if err := dbm.Main.QueryRowContext(ctx, "SELECT id FROM media_blacklist WHERE username = 'alice' LIMIT 1").Scan(&memberBLID); err != nil {
		t.Fatalf("lookup member blacklist id: %v", err)
	}

	doKey := func(key, method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if key != "" {
			req.Header.Set("X-Api-Key", key)
		} else {
			req.AddCookie(ownerCookie)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// 1. GET /api/v1/settings: read-only API key must NOT receive owner-only settings (staging_dir, media_dir, auth_mode).
	rec := doKey(readKey, http.MethodGet, "/api/v1/settings", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("read key GET /settings = %d: %s", rec.Code, rec.Body.String())
	}
	var readSettings map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &readSettings); err != nil {
		t.Fatal(err)
	}
	for _, secretKey := range []string{"staging_dir", "media_dir", "auth_mode"} {
		if _, leaked := readSettings[secretKey]; leaked {
			t.Errorf("read-only API key leaked owner setting %q in GET /api/v1/settings", secretKey)
		}
	}
	// Admin API key still sees owner settings.
	rec = doKey(adminKey, http.MethodGet, "/api/v1/settings", "")
	var adminSettings map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &adminSettings); err != nil {
		t.Fatal(err)
	}
	if _, ok := adminSettings["auth_mode"]; !ok {
		t.Errorf("admin API key should still receive auth_mode in GET /api/v1/settings")
	}

	// 2. GET /api/v1/player/library: read-only API key must NOT receive host media_dir.
	rec = doKey(readKey, http.MethodGet, "/api/v1/player/library", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("read key GET /player/library = %d: %s", rec.Code, rec.Body.String())
	}
	var readLib map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &readLib); err != nil {
		t.Fatal(err)
	}
	if dir, _ := readLib["media_dir"].(string); dir != "" {
		t.Errorf("read-only API key leaked host media_dir=%q", dir)
	}

	// 3. GET /api/v1/downloads: read-only API key must NOT receive server paths, client_name, or last_error.
	rec = doKey(readKey, http.MethodGet, "/api/v1/downloads", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("read key GET /downloads = %d: %s", rec.Code, rec.Body.String())
	}
	var readDLs []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &readDLs); err != nil {
		t.Fatal(err)
	}
	if len(readDLs) != 1 {
		t.Fatalf("expected 1 download, got %d", len(readDLs))
	}
	for _, field := range []string{"client_name", "external_id", "staging_path", "final_path", "last_error"} {
		if v, _ := readDLs[0][field].(string); v != "" {
			t.Errorf("read-only API key leaked downloads.%s = %q", field, v)
		}
	}

	// 4. GET /api/v1/requests: read-only API key must NOT see another member's private request.
	rec = doKey(readKey, http.MethodGet, "/api/v1/requests", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("read key GET /requests = %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "private member note") {
		t.Errorf("read-only API key leaked another member's request: %s", rec.Body.String())
	}

	// 5. GET /api/v1/dashboard/summary: read-only API key must NOT receive owner ops telemetry.
	rec = doKey(readKey, http.MethodGet, "/api/v1/dashboard/summary", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("read key GET /dashboard/summary = %d: %s", rec.Code, rec.Body.String())
	}
	var sum map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &sum); err != nil {
		t.Fatal(err)
	}
	if sum["ops"] != nil {
		t.Errorf("read-only API key leaked owner ops telemetry in /dashboard/summary: %v", sum["ops"])
	}

	// 6. POST /api/v1/blacklist (global) & DELETE /api/v1/blacklist/{memberID}: write-only (non-admin) key must be forbidden.
	rec = doKey(writeKey, http.MethodPost, "/api/v1/blacklist", `{"scope":"global","tmdb_id":99999,"media_type":"movie","title":"Blocked"}`)
	if rec.Code != http.StatusForbidden {
		t.Errorf("write-only API key POST global blacklist = %d, want 403 (%s)", rec.Code, rec.Body.String())
	}
	rec = doKey(writeKey, http.MethodDelete, fmt.Sprintf("/api/v1/blacklist/%d", memberBLID), "")
	if rec.Code != http.StatusForbidden {
		t.Errorf("write-only API key DELETE member blacklist = %d, want 403 (%s)", rec.Code, rec.Body.String())
	}
	// Admin API key still allowed to add global blacklist entries.
	rec = doKey(adminKey, http.MethodPost, "/api/v1/blacklist", `{"scope":"global","tmdb_id":99999,"media_type":"movie","title":"Blocked"}`)
	if rec.Code != http.StatusCreated {
		t.Errorf("admin API key POST global blacklist = %d, want 201 (%s)", rec.Code, rec.Body.String())
	}
}

func TestWriteOnlyOwnerAPIKeyCannotAutoApproveRequests(t *testing.T) {
	srv, authSvc, dbm, ownerCookie, _, _, _ := setupMCPRBACServer(t)
	h := srv.Handler()
	ctx := context.Background()

	var ownerID int64
	if err := dbm.Main.QueryRowContext(ctx, "SELECT id FROM users WHERE role = 'owner' ORDER BY id ASC LIMIT 1").Scan(&ownerID); err != nil {
		t.Fatalf("lookup owner: %v", err)
	}
	_, writeKey, err := authSvc.CreateAPIKey(ctx, ownerID, "Request Bot", []string{auth.ScopeRead, auth.ScopeWrite})
	if err != nil {
		t.Fatalf("create write key: %v", err)
	}
	_, adminKey, err := authSvc.CreateAPIKey(ctx, ownerID, "Admin Bot", []string{auth.ScopeAdmin})
	if err != nil {
		t.Fatalf("create admin key: %v", err)
	}

	// Ensure auto-approve members is off.
	optReq := httptest.NewRequest(http.MethodPatch, "/api/v1/requests/options", strings.NewReader(`{"auto_approve_members":false}`))
	optReq.Header.Set("Content-Type", "application/json")
	optReq.AddCookie(ownerCookie)
	optRec := httptest.NewRecorder()
	h.ServeHTTP(optRec, optReq)
	if optRec.Code != http.StatusOK {
		t.Fatalf("patch request options = %d: %s", optRec.Code, optRec.Body.String())
	}

	// Write-only owner API key creates a PENDING request (must NOT auto-approve or trigger auto-hunt).
	req := httptest.NewRequest(http.MethodPost, "/api/v1/requests", strings.NewReader(`{"media_type":"movie","tmdb_id":157336,"title":"Interstellar","year":2014}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Api-Key", writeKey)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("write-only key POST /requests = %d, want 201 (%s)", rec.Code, rec.Body.String())
	}
	var created struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Status != "pending" {
		t.Fatalf("write-only API key request status = %q, want pending (must not auto-approve without ScopeAdmin)", created.Status)
	}

	// Admin API key still auto-approves immediately.
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/requests", strings.NewReader(`{"media_type":"movie","tmdb_id":27205,"title":"Inception","year":2010}`))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("X-Api-Key", adminKey)
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusCreated {
		t.Fatalf("admin key POST /requests = %d, want 201 (%s)", rec2.Code, rec2.Body.String())
	}
	created = struct {
		Status string `json:"status"`
	}{}
	if err := json.Unmarshal(rec2.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Status != "approved" {
		t.Fatalf("admin API key request status = %q, want approved", created.Status)
	}
}

func TestReadOnlyOwnerAPIKeySSEHidesOwnerEvents(t *testing.T) {
	srv, authSvc, dbm, ownerCookie, memberCookie, _, _ := setupMCPRBACServer(t)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	ctx := context.Background()

	var ownerID int64
	if err := dbm.Main.QueryRowContext(ctx, "SELECT id FROM users WHERE role = 'owner' ORDER BY id ASC LIMIT 1").Scan(&ownerID); err != nil {
		t.Fatalf("lookup owner: %v", err)
	}
	_, readKey, err := authSvc.CreateAPIKey(ctx, ownerID, "SSE Read", []string{auth.ScopeRead})
	if err != nil {
		t.Fatalf("create read key: %v", err)
	}

	sseCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(sseCtx, http.MethodGet, ts.URL+"/api/v1/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Api-Key", readKey)
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatalf("open SSE: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("SSE status = %d, want 200", resp.StatusCode)
	}

	reader := bufio.NewReader(resp.Body)
	// Wait for the initial ": connected" comment so the subscription is active before publishing.
	for {
		line, rerr := reader.ReadString('\n')
		if rerr != nil {
			t.Fatalf("read SSE banner: %v", rerr)
		}
		if strings.Contains(line, "connected") {
			break
		}
	}

	// Trigger an owner-only event (backup), another member's request, and a public movie.added sentinel.
	postCookie := func(c *http.Cookie, path, body string) {
		r, _ := http.NewRequestWithContext(ctx, http.MethodPost, ts.URL+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(c)
		res, err := ts.Client().Do(r)
		if err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusCreated && res.StatusCode != http.StatusOK {
			t.Fatalf("POST %s = %d", path, res.StatusCode)
		}
	}
	postCookie(ownerCookie, "/api/v1/system/backup", `{}`)
	postCookie(memberCookie, "/api/v1/requests", `{"media_type":"movie","tmdb_id":603,"title":"The Matrix","year":1999}`)
	postCookie(ownerCookie, "/api/v1/movies", `{"title":"Public Movie","year":2024,"tmdb_id":55555}`)

	var got []string
	for {
		line, rerr := reader.ReadString('\n')
		if rerr != nil {
			t.Fatalf("read SSE events before sentinel: %v (got=%v)", rerr, got)
		}
		if strings.HasPrefix(line, "event: ") {
			evType := strings.TrimSpace(strings.TrimPrefix(line, "event: "))
			got = append(got, evType)
			if evType == "movie.added" {
				break
			}
		}
	}
	for _, evType := range got {
		if evType == "system.backup_created" || evType == "request.created" {
			t.Fatalf("read-only API key received owner/private SSE event %q (all=%v)", evType, got)
		}
	}
}
