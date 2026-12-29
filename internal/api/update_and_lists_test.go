package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/importlists"
	"github.com/vibarr/vibarr/internal/netguard"
	"github.com/vibarr/vibarr/internal/updatecheck"
)

type apiListsFakeResolver struct {
	hits map[int64]importlists.ResolvedMedia
}

func (f *apiListsFakeResolver) LookupByTMDBID(ctx context.Context, mediaType string, tmdbID int64) (*importlists.ResolvedMedia, error) {
	if m, ok := f.hits[tmdbID]; ok {
		cp := m
		return &cp, nil
	}
	return nil, nil
}

func (f *apiListsFakeResolver) FindByIMDbID(ctx context.Context, imdbID string, preferredMediaType string) (*importlists.ResolvedMedia, error) {
	if imdbID == "tt1375666" {
		m := f.hits[27205]
		return &m, nil
	}
	return nil, nil
}

func (f *apiListsFakeResolver) SearchByTitleYear(ctx context.Context, mediaType string, title string, year int) (*importlists.ResolvedMedia, error) {
	return nil, nil
}

func newUpdateAndListsTestEnv(t *testing.T) (*supporterTestEnv, *httptest.Server) {
	t.Helper()
	srv := newInternalTestServer(t)

	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/version.json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"latest_version":"1.2.0",
				"min_recommended_version":"1.0.0",
				"security_update":true,
				"published_at":"2026-12-28T00:00:00Z",
				"release_url":"https://vibarr.com/download/",
				"release_notes_url":"https://github.com/Vibarr-com/Vibarr.com/releases/latest",
				"summary":"Security and stability update."
			}`))
		case "/watchlist.rss":
			w.Header().Set("Content-Type", "application/rss+xml")
			_, _ = w.Write([]byte(`<?xml version="1.0"?>
<rss version="2.0"><channel>
  <item><title>Inception (2010)</title><link>https://www.imdb.com/title/tt1375666/</link></item>
  <item><tmdb_id>603</tmdb_id><title>The Matrix (1999)</title></item>
</channel></rss>`))
		}
	}))
	t.Cleanup(upstream.Close)

	tlsLoopClient := netguard.NewHTTPClient(netguard.ClientConfig{
		Timeout:                8 * time.Second,
		ResponseHeaderTimeout:  8 * time.Second,
		MaxResponseHeaderBytes: 64 << 10,
		AllowLoopback:          true,
		HTTPSOnly:              true,
		MaxRedirects:           3,
	})
	tlsLoopClient.Transport.(*http.Transport).TLSClientConfig = upstream.Client().Transport.(*http.Transport).TLSClientConfig

	now := time.Date(2026, 12, 29, 2, 0, 0, 0, time.UTC)
	srv.SetUpdateChecker(updatecheck.NewChecker(updatecheck.Options{
		CurrentVersion:        "0.0.443",
		PrimaryURL:            upstream.URL + "/version.json",
		FallbackURL:           upstream.URL + "/version.json",
		InstallMethod:         "docker",
		HTTPClient:            tlsLoopClient,
		EnabledFunc:           updatecheck.EnabledFromDB(srv.db),
		MinManualInterval:     30 * time.Second,
		Now:                   func() time.Time { return now },
		AllowLoopbackForTests: true,
	}))

	resolver := &apiListsFakeResolver{
		hits: map[int64]importlists.ResolvedMedia{
			27205: {TMDBID: 27205, MediaType: "movie", Title: "Inception", Year: 2010},
			603:   {TMDBID: 603, MediaType: "movie", Title: "The Matrix", Year: 1999},
		},
	}
	listSvc := importlists.NewService(srv.db, srv.requests, resolver)
	listSvc.SetGatesProvider(srv.requestGates)
	listSvc.SetHTTPClientForTests(tlsLoopClient, true)
	srv.SetImportLists(listSvc)

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	env := &supporterTestEnv{t: t, srv: srv, ts: ts}
	st, body, cookies := env.doJSON(http.MethodPost, "/api/v1/auth/setup", map[string]any{
		"setup_token": "api-tests-setup-token",
		"username":    "owner",
		"password":    "OwnerPassword123!",
	}, nil)
	if st != http.StatusCreated {
		t.Fatalf("setup owner = %d %s", st, string(body))
	}
	var ownerUser auth.User
	_ = json.Unmarshal(body, &ownerUser)
	env.ownerID = ownerUser.ID
	env.ownerCookie = findCookieByName(cookies, auth.SessionCookieName)

	st, body, _ = env.doJSON(http.MethodPost, "/api/v1/users", map[string]any{
		"username": "member1",
		"email":    "member1@example.com",
		"password": "MemberPassword123!",
		"role":     "member",
	}, []*http.Cookie{env.ownerCookie})
	if st != http.StatusCreated {
		t.Fatalf("create member = %d %s", st, string(body))
	}
	env.memCookie = env.login("member1", "MemberPassword123!")

	st, body, _ = env.doJSON(http.MethodPost, "/api/v1/users", map[string]any{
		"username": "kid1",
		"password": "KidPassword123!",
		"role":     "kid",
	}, []*http.Cookie{env.ownerCookie})
	if st != http.StatusCreated {
		t.Fatalf("create kid = %d %s", st, string(body))
	}
	env.kidCookie = env.login("kid1", "KidPassword123!")

	return env, upstream
}

func TestUpdateAndImportListRoutesRBACMatrix(t *testing.T) {
	env, _ := newUpdateAndListsTestEnv(t)

	routes := []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodGet, "/api/v1/system/update-status", nil},
		{http.MethodPost, "/api/v1/system/update-check", map[string]any{}},
		{http.MethodGet, "/api/v1/import-lists", nil},
		{http.MethodPost, "/api/v1/import-lists", map[string]any{"name": "L", "url": "https://example.com/rss"}},
		{http.MethodPatch, "/api/v1/import-lists/1", map[string]any{"enabled": false}},
		{http.MethodDelete, "/api/v1/import-lists/1", nil},
		{http.MethodPost, "/api/v1/import-lists/1/sync", map[string]any{}},
	}

	for _, rt := range routes {
		// Anonymous -> 401
		code, _, _ := env.doJSON(rt.method, rt.path, rt.body, nil)
		if code != http.StatusUnauthorized {
			t.Errorf("anon %s %s = %d, want 401", rt.method, rt.path, code)
		}
		// Member -> 403
		code, _, _ = env.doJSON(rt.method, rt.path, rt.body, []*http.Cookie{env.memCookie})
		if code != http.StatusForbidden {
			t.Errorf("member %s %s = %d, want 403", rt.method, rt.path, code)
		}
		// Kid -> 403
		code, _, _ = env.doJSON(rt.method, rt.path, rt.body, []*http.Cookie{env.kidCookie})
		if code != http.StatusForbidden {
			t.Errorf("kid %s %s = %d, want 403", rt.method, rt.path, code)
		}
	}
}

func TestSystemUpdateEndpointsAndImportListsLifecycle(t *testing.T) {
	env, upstream := newUpdateAndListsTestEnv(t)
	ownerCookies := []*http.Cookie{env.ownerCookie}

	// 1. Initial GET /api/v1/system/update-status returns cached baseline before network check.
	code, body, _ := env.doJSON(http.MethodGet, "/api/v1/system/update-status", nil, ownerCookies)
	if code != http.StatusOK {
		t.Fatalf("GET update-status = %d %s", code, string(body))
	}
	var st updatecheck.Status
	if err := json.Unmarshal(body, &st); err != nil {
		t.Fatalf("unmarshal status: %v", err)
	}
	if st.CurrentVersion != "0.0.443" || st.InstallMethod != "docker" || !st.Enabled {
		t.Fatalf("unexpected initial update-status: %+v", st)
	}

	// 2. POST /api/v1/system/update-check fetches manifest and marks update_available & security_urgent.
	code, body, _ = env.doJSON(http.MethodPost, "/api/v1/system/update-check", map[string]any{}, ownerCookies)
	if code != http.StatusOK {
		t.Fatalf("POST update-check = %d %s", code, string(body))
	}
	_ = json.Unmarshal(body, &st)
	if !st.UpdateAvailable || !st.SecurityUrgent || st.LatestVersion != "1.2.0" {
		t.Fatalf("unexpected checked update-status: %+v", st)
	}

	// 3. Immediate second POST /api/v1/system/update-check returns 429 rate-limited.
	code, _, _ = env.doJSON(http.MethodPost, "/api/v1/system/update-check", map[string]any{}, ownerCookies)
	if code != http.StatusTooManyRequests {
		t.Fatalf("second POST update-check = %d, want 429", code)
	}

	// 4. Create import list via POST /api/v1/import-lists, verifying URL token redaction and clamping.
	code, body, _ = env.doJSON(http.MethodPost, "/api/v1/import-lists", map[string]any{
		"name":              "IMDb Watchlist",
		"kind":              "imdb_rss",
		"url":               upstream.URL + "/watchlist.rss?token=secret_feed_token_abcdef123456",
		"media_type":        "movie",
		"auto_approve":      false,
		"max_per_sync":      99,
		"sync_interval_min": 5,
	}, ownerCookies)
	if code != http.StatusCreated {
		t.Fatalf("POST import-lists = %d %s", code, string(body))
	}
	var created importlists.ImportList
	_ = json.Unmarshal(body, &created)
	if created.ID <= 0 || created.MaxPerSync != 50 || created.SyncIntervalMin != 15 {
		t.Fatalf("unexpected created list clamping: %+v", created)
	}
	if strings.Contains(created.URL, "secret_feed_token_abcdef123456") {
		t.Fatalf("secret query token leaked in POST response: %q", created.URL)
	}

	// 5. PATCH /api/v1/import-lists/{id} updates max_per_sync without overwriting redacted URL.
	listPath := "/api/v1/import-lists/" + strconv.FormatInt(created.ID, 10)
	code, body, _ = env.doJSON(http.MethodPatch, listPath, map[string]any{
		"name":         "IMDb Movies",
		"url":          created.URL,
		"max_per_sync": 10,
	}, ownerCookies)
	if code != http.StatusOK {
		t.Fatalf("PATCH import-lists = %d %s", code, string(body))
	}

	// 6. POST /api/v1/import-lists/{id}/sync fetches RSS, resolves TMDB IDs, and submits requests.
	code, body, _ = env.doJSON(http.MethodPost, listPath+"/sync", map[string]any{}, ownerCookies)
	if code != http.StatusOK {
		t.Fatalf("POST sync = %d %s", code, string(body))
	}
	var syncRes importlists.SyncResult
	_ = json.Unmarshal(body, &syncRes)
	if syncRes.AddedCount != 2 || syncRes.List.LastAddedCount != 2 {
		t.Fatalf("unexpected sync result: %+v", syncRes)
	}

	// 7. GET /api/v1/import-lists lists the synced feed with redacted URL.
	code, body, _ = env.doJSON(http.MethodGet, "/api/v1/import-lists", nil, ownerCookies)
	if code != http.StatusOK {
		t.Fatalf("GET import-lists = %d %s", code, string(body))
	}
	var allLists []importlists.ImportList
	_ = json.Unmarshal(body, &allLists)
	if len(allLists) != 1 || strings.Contains(allLists[0].URL, "secret_feed_token_abcdef123456") {
		t.Fatalf("unexpected GET import-lists payload: %+v", allLists)
	}

	// 8. DELETE /api/v1/import-lists/{id} removes the list.
	code, _, _ = env.doJSON(http.MethodDelete, listPath, nil, ownerCookies)
	if code != http.StatusOK {
		t.Fatalf("DELETE import-lists = %d", code)
	}
	code, _, _ = env.doJSON(http.MethodDelete, listPath, nil, ownerCookies)
	if code != http.StatusNotFound {
		t.Fatalf("second DELETE import-lists = %d, want 404", code)
	}
}

func TestImportListSyncInternalFailureHidesDatabaseError(t *testing.T) {
	env, _ := newUpdateAndListsTestEnv(t)
	ctx := context.Background()
	if err := env.srv.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "DROP TABLE import_lists")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	code, body, _ := env.doJSON(http.MethodPost, "/api/v1/import-lists/1/sync", map[string]any{}, []*http.Cookie{env.ownerCookie})
	if code != http.StatusInternalServerError {
		t.Fatalf("sync = %d %s, want 500", code, string(body))
	}
	if strings.Contains(string(body), "import_lists") || strings.Contains(string(body), "no such table") {
		t.Fatalf("database error reached the answer: %s", string(body))
	}
}
