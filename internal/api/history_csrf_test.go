package api_test

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
)

func TestCSRFProtectionCrossSiteSameSiteAndAPIKey(t *testing.T) {
	srv, authSvc, _, ownerCookie, _, _, ownerID := setupMCPRBACServer(t)
	h := srv.Handler()

	// 1. Cookie POST with Sec-Fetch-Site: cross-site -> 403 Forbidden
	crossReq := httptest.NewRequest(http.MethodPatch, "/api/v1/settings", strings.NewReader(`{"instance_name":"Pwned"}`))
	crossReq.AddCookie(ownerCookie)
	crossReq.Header.Set("Sec-Fetch-Site", "cross-site")
	crossRec := httptest.NewRecorder()
	h.ServeHTTP(crossRec, crossReq)
	if crossRec.Code != http.StatusForbidden {
		t.Fatalf("cross-site CSRF request: got %d, want 403", crossRec.Code)
	}

	// 2. Cookie POST with Sec-Fetch-Site: same-site (sibling port on same host!) -> 403 Forbidden
	sibReq := httptest.NewRequest(http.MethodPatch, "/api/v1/settings", strings.NewReader(`{"instance_name":"Sibling"}`))
	sibReq.AddCookie(ownerCookie)
	sibReq.Header.Set("Sec-Fetch-Site", "same-site")
	sibRec := httptest.NewRecorder()
	h.ServeHTTP(sibRec, sibReq)
	if sibRec.Code != http.StatusForbidden {
		t.Fatalf("same-site sibling-port CSRF request: got %d, want 403", sibRec.Code)
	}

	// 3. Cookie PATCH with Sec-Fetch-Site: same-origin -> 200 OK
	sameReq := httptest.NewRequest(http.MethodPatch, "/api/v1/settings", strings.NewReader(`{"instance_name":"Vibarr Home"}`))
	sameReq.AddCookie(ownerCookie)
	sameReq.Header.Set("Sec-Fetch-Site", "same-origin")
	sameRec := httptest.NewRecorder()
	h.ServeHTTP(sameRec, sameReq)
	if sameRec.Code != http.StatusOK {
		t.Fatalf("same-origin request: got %d %s, want 200", sameRec.Code, sameRec.Body.String())
	}

	// 4. Non-browser API-key request with no Sec-Fetch-Site/Origin -> 200 OK
	_, adminKey, err := authSvc.CreateAPIKey(context.Background(), ownerID, "CLI", []string{auth.ScopeAdmin})
	if err != nil {
		t.Fatal(err)
	}
	apiReq := httptest.NewRequest(http.MethodPatch, "/api/v1/settings", strings.NewReader(`{"instance_name":"Vibarr API"}`))
	apiReq.Header.Set("Authorization", "Bearer "+adminKey)
	apiRec := httptest.NewRecorder()
	h.ServeHTTP(apiRec, apiReq)
	if apiRec.Code != http.StatusOK {
		t.Fatalf("API-key request without Origin: got %d %s, want 200", apiRec.Code, apiRec.Body.String())
	}
}

func TestActivityHistoryAndLogsRoutesOwnerOnlyAndSSE(t *testing.T) {
	srv, _, _, ownerCookie, memberCookie, kidCookie, _ := setupMCPRBACServer(t)
	h := srv.Handler()

	// 1. Member and kid receive 403 on all history & logs endpoints
	ownerOnly := []struct{ method, path string }{
		{http.MethodGet, "/api/v1/activity/history"},
		{http.MethodGet, "/api/v1/activity/history/types"},
		{http.MethodGet, "/api/v1/activity/history/export?format=csv"},
		{http.MethodGet, "/api/v1/activity/history/1"},
		{http.MethodDelete, "/api/v1/activity/history?before=2025-01-01"},
		{http.MethodGet, "/api/v1/system/logs"},
	}
	for _, ep := range ownerOnly {
		for _, ck := range []*http.Cookie{memberCookie, kidCookie} {
			req := httptest.NewRequest(ep.method, ep.path, nil)
			req.AddCookie(ck)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("RBAC FAIL on %s %s: got %d, want 403", ep.method, ep.path, rec.Code)
			}
		}
	}

	// 2. Owner queries history, types, bad params -> 400, export CSV
	badReq := httptest.NewRequest(http.MethodGet, "/api/v1/activity/history?level=critical", nil)
	badReq.AddCookie(ownerCookie)
	badRec := httptest.NewRecorder()
	h.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("bad level param: got %d, want 400", badRec.Code)
	}

	okReq := httptest.NewRequest(http.MethodGet, "/api/v1/activity/history?limit=25", nil)
	okReq.AddCookie(ownerCookie)
	okRec := httptest.NewRecorder()
	h.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK || !strings.Contains(okRec.Body.String(), `"items"`) {
		t.Fatalf("owner history: got %d %s", okRec.Code, okRec.Body.String())
	}

	// 3. Logs ring + SSE Last-Event-ID resume
	e1 := srv.LogsRing().Append("info", "test", "first-log-line", nil)
	e2 := srv.LogsRing().Append("warn", "test", "second-log-line", map[string]any{"k": "v"})

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	sseReq := httptest.NewRequest(http.MethodGet, "/api/v1/system/logs/stream", nil).WithContext(ctx)
	sseReq.AddCookie(ownerCookie)
	sseReq.Header.Set("Last-Event-ID", strings.TrimSpace(string(rune('0'))))
	// Use exact e1.Seq so only e2 is replayed
	sseReq.Header.Set("Last-Event-ID", int64Str(e1.Seq))
	sseRec := httptest.NewRecorder()
	h.ServeHTTP(sseRec, sseReq)
	body := sseRec.Body.String()
	if strings.Contains(body, "first-log-line") || !strings.Contains(body, "second-log-line") {
		t.Fatalf("SSE Last-Event-ID resume mismatch (e1=%d e2=%d): body=%s", e1.Seq, e2.Seq, body)
	}
	_ = bufio.NewReader(strings.NewReader(body))
}

func int64Str(v int64) string {
	if v == 0 {
		return "0"
	}
	var digits []byte
	for v > 0 {
		digits = append([]byte{byte('0' + v%10)}, digits...)
		v /= 10
	}
	return string(digits)
}
