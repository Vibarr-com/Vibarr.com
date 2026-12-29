package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/api"
	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
)

func setupMCPRBACServer(t *testing.T) (*api.Server, *auth.Service, *db.Manager, *http.Cookie, *http.Cookie, *http.Cookie, int64) {
	t.Helper()
	dir := t.TempDir()
	cfg := &config.Config{Host: "127.0.0.1", Port: 9705, ConfigDir: dir}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatal(err)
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
	ownerTok, err := authSvc.CreateSession(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	member, err := authSvc.CreateHouseholdUser(ctx, auth.CreateUserInput{
		Username: "alice", Password: "memberpass123", Role: "member", WeeklyQuota: 3, MaxRating: "PG-13",
	})
	if err != nil {
		t.Fatal(err)
	}
	memberTok, err := authSvc.CreateSession(ctx, member.ID)
	if err != nil {
		t.Fatal(err)
	}
	kid, err := authSvc.CreateHouseholdUser(ctx, auth.CreateUserInput{
		Username: "kiddo", Password: "kidpass1234", Role: "kid", WeeklyQuota: 2, MaxRating: "G",
	})
	if err != nil {
		t.Fatal(err)
	}
	kidTok, err := authSvc.CreateSession(ctx, kid.ID)
	if err != nil {
		t.Fatal(err)
	}

	return srv, authSvc, dbm,
		&http.Cookie{Name: auth.SessionCookieName, Value: ownerTok},
		&http.Cookie{Name: auth.SessionCookieName, Value: memberTok},
		&http.Cookie{Name: auth.SessionCookieName, Value: kidTok},
		owner.ID
}

func doMCP(h http.Handler, body string, cookie *http.Cookie, bearer string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestMCPNoDestructiveToolsRegistered(t *testing.T) {
	srv, _, _, _, _, _, _ := setupMCPRBACServer(t)
	forbidden := regexp.MustCompile(`(?i)(delete|restore|apply|api_key|wireguard|user_|reset)`)
	names := srv.MCPHandler().RegisteredToolNames()
	if len(names) < 15 {
		t.Fatalf("expected at least 15 MCP tools registered, got %d", len(names))
	}
	for _, n := range names {
		if forbidden.MatchString(n) {
			t.Fatalf("SECURITY VIOLATION: destructive/forbidden MCP tool registered: %q", n)
		}
	}
}

func TestMCPProtocolComplianceAndScopes(t *testing.T) {
	srv, authSvc, _, ownerCookie, memberCookie, kidCookie, ownerID := setupMCPRBACServer(t)
	h := srv.Handler()
	ctx := context.Background()

	// Seed 2 movies
	for _, title := range []string{"Allowed Kids Movie", "Rated R Thriller"} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/movies", strings.NewReader(fmt.Sprintf(`{"title":%q,"year":2026}`, title)))
		req.AddCookie(ownerCookie)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated {
			t.Fatalf("seed movie %s: %d %s", title, rec.Code, rec.Body.String())
		}
	}

	// Create owner read-only key, owner mcp:write key (non-admin), and owner admin key
	readPrefix, readKey, err := authSvc.CreateAPIKey(ctx, ownerID, "Read Agent", []string{auth.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	_, mcpWriteKey, err := authSvc.CreateAPIKey(ctx, ownerID, "MCP Write Agent", []string{auth.ScopeMCPWrite})
	if err != nil {
		t.Fatal(err)
	}
	_, adminKey, err := authSvc.CreateAPIKey(ctx, ownerID, "Owner Admin Agent", []string{auth.ScopeAdmin})
	if err != nil {
		t.Fatal(err)
	}

	// 1. initialize via Authorization: Bearer vbr_...
	initRec := doMCP(h, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`, nil, readKey)
	if initRec.Code != http.StatusOK || initRec.Header().Get("Mcp-Protocol-Version") != "2025-06-18" {
		t.Fatalf("initialize failed: %d hdr=%q body=%s", initRec.Code, initRec.Header().Get("Mcp-Protocol-Version"), initRec.Body.String())
	}

	// 2. notifications/initialized -> 202 Accepted empty body
	notifRec := doMCP(h, `{"jsonrpc":"2.0","method":"notifications/initialized"}`, nil, readKey)
	if notifRec.Code != http.StatusAccepted || notifRec.Body.Len() != 0 {
		t.Fatalf("notification: got %d body=%q, want 202 empty", notifRec.Code, notifRec.Body.String())
	}

	// 3. ping -> 200 {}
	pingRec := doMCP(h, `{"jsonrpc":"2.0","id":2,"method":"ping"}`, nil, readKey)
	if pingRec.Code != http.StatusOK || strings.Contains(pingRec.Body.String(), `"error"`) {
		t.Fatalf("ping failed: %d %s", pingRec.Code, pingRec.Body.String())
	}

	// 4. Batch array rejected with -32600; oversized body rejected with -32600; text/plain -> 415
	batchRec := doMCP(h, `[{"jsonrpc":"2.0","id":1,"method":"ping"}]`, nil, readKey)
	if !strings.Contains(batchRec.Body.String(), "-32600") {
		t.Fatalf("expected -32600 on batch, got %s", batchRec.Body.String())
	}
	bigRec := doMCP(h, `{"jsonrpc":"2.0","id":1,"method":"ping","params":{"pad":"`+strings.Repeat("x", 70*1024)+`"}}`, nil, readKey)
	if !strings.Contains(bigRec.Body.String(), "-32600") {
		t.Fatalf("expected -32600 on >64KiB body, got %s", bigRec.Body.String())
	}
	ctReq := httptest.NewRequest(http.MethodPost, "/api/v1/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	ctReq.Header.Set("Content-Type", "text/plain")
	ctReq.AddCookie(ownerCookie)
	ctRec := httptest.NewRecorder()
	h.ServeHTTP(ctRec, ctReq)
	if ctRec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("text/plain on MCP: got %d, want 415", ctRec.Code)
	}

	// 5. Read-only API key: REST mutations MUST return 403; MCP write tools MUST return -32602!
	restDel := httptest.NewRequest(http.MethodDelete, "/api/v1/movies/1", nil)
	restDel.Header.Set("Authorization", "Bearer "+readKey)
	restDelRec := httptest.NewRecorder()
	h.ServeHTTP(restDelRec, restDel)
	if restDelRec.Code != http.StatusForbidden {
		t.Fatalf("read key DELETE /movies/1: got %d, want 403", restDelRec.Code)
	}
	restOwner := httptest.NewRequest(http.MethodGet, "/api/v1/users", nil)
	restOwner.Header.Set("Authorization", "Bearer "+readKey)
	restOwnerRec := httptest.NewRecorder()
	h.ServeHTTP(restOwnerRec, restOwner)
	if restOwnerRec.Code != http.StatusForbidden {
		t.Fatalf("read key GET /users (owner-only admin): got %d, want 403", restOwnerRec.Code)
	}
	mcpWriteDenied := doMCP(h, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"library_add_movie","arguments":{"title":"Blocked"}}}`, nil, readKey)
	if !strings.Contains(mcpWriteDenied.Body.String(), "-32602") {
		t.Fatalf("read key calling write tool should return -32602, got %s", mcpWriteDenied.Body.String())
	}

	// 6. Non-admin mcp:write owner key cannot invoke owner-only tools or REST mutations;
	// owner admin key can call library_add_movie, backup_create (rate-limited on 2nd call), and schedule_run_now (smart_cleanup REFUSED).
	bkDenied := doMCP(h, `{"jsonrpc":"2.0","id":40,"method":"tools/call","params":{"name":"backup_create","arguments":{}}}`, nil, mcpWriteKey)
	if !strings.Contains(bkDenied.Body.String(), "-32602") {
		t.Fatalf("non-admin mcp:write key calling backup_create should return -32602, got %s", bkDenied.Body.String())
	}
	addRec := doMCP(h, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"library_add_movie","arguments":{"title":"MCP Added Film","year":2026}}}`, nil, adminKey)
	if !strings.Contains(addRec.Body.String(), `"isError":false`) || !strings.Contains(addRec.Body.String(), "MCP Added Film") {
		t.Fatalf("admin library_add_movie failed: %s", addRec.Body.String())
	}
	bk1 := doMCP(h, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"backup_create","arguments":{}}}`, nil, adminKey)
	if !strings.Contains(bk1.Body.String(), `"isError":false`) || !strings.Contains(bk1.Body.String(), "vibarr_mcp_") {
		t.Fatalf("backup_create 1st call failed: %s", bk1.Body.String())
	}
	bk2 := doMCP(h, `{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"backup_create","arguments":{}}}`, nil, adminKey)
	if !strings.Contains(bk2.Body.String(), `"isError":true`) || !strings.Contains(bk2.Body.String(), "rate limit") {
		t.Fatalf("backup_create 2nd call should be rate-limited, got %s", bk2.Body.String())
	}
	schedBad := doMCP(h, `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"schedule_run_now","arguments":{"task":"smart_cleanup"}}}`, nil, adminKey)
	if !strings.Contains(schedBad.Body.String(), `"isError":true`) {
		t.Fatalf("smart_cleanup over MCP MUST be refused, got %s", schedBad.Body.String())
	}
	// mcp:write key MUST still get 403 on non-MCP REST mutation POST /api/v1/movies
	restPost := httptest.NewRequest(http.MethodPost, "/api/v1/movies", strings.NewReader(`{"title":"Should Fail"}`))
	restPost.Header.Set("Authorization", "Bearer "+mcpWriteKey)
	restPostRec := httptest.NewRecorder()
	h.ServeHTTP(restPostRec, restPost)
	if restPostRec.Code != http.StatusForbidden {
		t.Fatalf("mcp:write key on REST POST /movies: got %d, want 403", restPostRec.Code)
	}

	// 7. Member session: owner tools hidden from tools/list; library_add_movie creates a request!
	memList := doMCP(h, `{"jsonrpc":"2.0","id":8,"method":"tools/list"}`, memberCookie, "")
	if strings.Contains(memList.Body.String(), "schedules_list") || strings.Contains(memList.Body.String(), "backup_create") {
		t.Fatalf("member tools/list leaked owner-only tools: %s", memList.Body.String())
	}
	memAdd := doMCP(h, `{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"library_add_movie","arguments":{"title":"Member Requested Movie","year":2025}}}`, memberCookie, "")
	if !strings.Contains(memAdd.Body.String(), `"mode":"request"`) {
		t.Fatalf("member library_add_movie must route to request mode, got %s", memAdd.Body.String())
	}

	// 8. Kid session: library_list returns [] (allowlist empty); write tool denied; REST sensitive routes return 403!
	kidLib := doMCP(h, `{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"library_list","arguments":{"media_type":"movie"}}}`, kidCookie, "")
	if strings.Contains(kidLib.Body.String(), "Rated R Thriller") {
		t.Fatalf("KID LEAK: kid saw non-allowlisted movie via MCP: %s", kidLib.Body.String())
	}
	kidWrite := doMCP(h, `{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"library_add_movie","arguments":{"title":"Kid Add"}}}`, kidCookie, "")
	if !strings.Contains(kidWrite.Body.String(), "-32602") {
		t.Fatalf("kid calling write tool MUST be denied with -32602, got %s", kidWrite.Body.String())
	}

	// Kid REST RBAC matrix
	kidForbidden := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/v1/jobs", ""},
		{http.MethodGet, "/api/v1/system/doctor", ""},
		{http.MethodGet, "/api/v1/system/fs/browse", ""},
		{http.MethodPost, "/api/v1/system/path/validate", `{"path":"/tmp"}`},
		{http.MethodGet, "/api/v1/system/network-ledger", ""},
		{http.MethodGet, "/api/v1/webhooks", ""},
		{http.MethodPost, "/api/v1/webhooks", `{"name":"x","url":"http://127.0.0.1:1"}`},
		{http.MethodGet, "/api/v1/apps", ""},
		{http.MethodGet, "/api/v1/indexers", ""},
		{http.MethodGet, "/api/v1/download-clients", ""},
		{http.MethodGet, "/api/v1/downloads", ""},
		{http.MethodPost, "/api/v1/movies", `{"title":"x"}`},
		{http.MethodDelete, "/api/v1/movies/1", ""},
		{http.MethodPost, "/api/v1/blacklist", `{"scope":"global","tmdb_id":1,"title":"x"}`},
	}
	for _, ep := range kidForbidden {
		req := httptest.NewRequest(ep.method, ep.path, strings.NewReader(ep.body))
		req.AddCookie(kidCookie)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("KID RBAC FAIL: %s %s got %d, want 403 (body=%s)", ep.method, ep.path, rec.Code, rec.Body.String())
		}
	}

	// Kid GET /api/v1/movies returns empty list when allowlist is empty
	kidMovies := httptest.NewRequest(http.MethodGet, "/api/v1/movies", nil)
	kidMovies.AddCookie(kidCookie)
	kidMoviesRec := httptest.NewRecorder()
	h.ServeHTTP(kidMoviesRec, kidMovies)
	if kidMoviesRec.Code != http.StatusOK || strings.TrimSpace(kidMoviesRec.Body.String()) != "[]" {
		t.Fatalf("kid GET /movies with empty allowlist: got %d %s, want []", kidMoviesRec.Code, kidMoviesRec.Body.String())
	}

	// 9. API key list + revoke
	listReq := httptest.NewRequest(http.MethodGet, "/api/v1/auth/api-keys", nil)
	listReq.AddCookie(ownerCookie)
	listRec := httptest.NewRecorder()
	h.ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK || !strings.Contains(listRec.Body.String(), readPrefix) {
		t.Fatalf("GET /auth/api-keys: %d %s", listRec.Code, listRec.Body.String())
	}
	revReq := httptest.NewRequest(http.MethodDelete, "/api/v1/auth/api-keys/"+readPrefix, nil)
	revReq.AddCookie(ownerCookie)
	revRec := httptest.NewRecorder()
	h.ServeHTTP(revRec, revReq)
	if revRec.Code != http.StatusOK {
		t.Fatalf("DELETE /auth/api-keys/%s: %d %s", readPrefix, revRec.Code, revRec.Body.String())
	}
	// Revoked key MUST now get 401!
	afterRev := doMCP(h, `{"jsonrpc":"2.0","id":12,"method":"ping"}`, nil, readKey)
	if afterRev.Code != http.StatusUnauthorized {
		t.Fatalf("revoked API key should return 401, got %d", afterRev.Code)
	}
	var dummy bytes.Buffer
	_ = json.NewEncoder(&dummy)
}
