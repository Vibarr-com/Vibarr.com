package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTVSeriesProfileAndRBAC(t *testing.T) {
	srv, _, _, ownerCookie, memberCookie, kidCookie, _ := setupMCPRBACServer(t)
	h := srv.Handler()

	doReq := func(ck *http.Cookie, method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if ck != nil {
			req.AddCookie(ck)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// Unknown profile on add -> 400.
	if rec := doReq(ownerCookie, http.MethodPost, "/api/v1/tv", `{"title":"Bad Prof","year":2024,"profile":"not-a-profile"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("add TV unknown profile = %d %s, want 400", rec.Code, rec.Body.String())
	}

	// Default profile when omitted -> 1080p-direct.
	rec1 := doReq(ownerCookie, http.MethodPost, "/api/v1/tv", `{"title":"Severance","year":2022,"initial_seasons":1,"eps_per_season":2}`)
	if rec1.Code != http.StatusCreated {
		t.Fatalf("add TV default profile = %d %s", rec1.Code, rec1.Body.String())
	}
	var s1 struct {
		ID      int64  `json:"id"`
		Profile string `json:"profile"`
	}
	_ = json.Unmarshal(rec1.Body.Bytes(), &s1)
	if s1.Profile != "1080p-direct" {
		t.Fatalf("default TV profile = %q, want 1080p-direct", s1.Profile)
	}

	patchPath := fmt.Sprintf("/api/v1/tv/%d/profile", s1.ID)

	// RBAC: anonymous 401, member 403, kid 403.
	if rec := doReq(nil, http.MethodPatch, patchPath, `{"profile":"2160p-dv-remux"}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anon PATCH tv profile = %d, want 401", rec.Code)
	}
	if rec := doReq(memberCookie, http.MethodPatch, patchPath, `{"profile":"2160p-dv-remux"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("member PATCH tv profile = %d, want 403", rec.Code)
	}
	if rec := doReq(kidCookie, http.MethodPatch, patchPath, `{"profile":"2160p-dv-remux"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("kid PATCH tv profile = %d, want 403", rec.Code)
	}

	// Validation: unknown profile -> 400, unknown series -> 404.
	if rec := doReq(ownerCookie, http.MethodPatch, patchPath, `{"profile":"no-such-profile"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("owner PATCH unknown profile = %d %s, want 400", rec.Code, rec.Body.String())
	}
	if rec := doReq(ownerCookie, http.MethodPatch, "/api/v1/tv/999999/profile", `{"profile":"2160p-dv-remux"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("owner PATCH unknown series = %d %s, want 404", rec.Code, rec.Body.String())
	}

	// Owner updates profile -> 200 and GET /api/v1/tv/{id} reflects it.
	okRec := doReq(ownerCookie, http.MethodPatch, patchPath, `{"profile":"2160p-dv-remux"}`)
	if okRec.Code != http.StatusOK || !strings.Contains(okRec.Body.String(), `"profile":"2160p-dv-remux"`) {
		t.Fatalf("owner PATCH tv profile = %d %s, want 200 2160p-dv-remux", okRec.Code, okRec.Body.String())
	}
	getRec := doReq(ownerCookie, http.MethodGet, fmt.Sprintf("/api/v1/tv/%d", s1.ID), "")
	if getRec.Code != http.StatusOK || !strings.Contains(getRec.Body.String(), `"profile":"2160p-dv-remux"`) {
		t.Fatalf("GET /api/v1/tv/%d after profile update = %d %s", s1.ID, getRec.Code, getRec.Body.String())
	}
}
