package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestDashboardSummaryRoleMatrixUpcomingAndBrake(t *testing.T) {
	srv, _, _, ownerCookie, memberCookie, kidCookie, _ := setupMCPRBACServer(t)
	fixedNow := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	srv.Calendar().SetClock(func() time.Time { return fixedNow })
	srv.Worker().SetDiskStatusForTest(true, 4.2) // Force Low-Disk Safety Brake ON
	h := srv.Handler()

	doReq := func(ck *http.Cookie, method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if ck != nil {
			req.AddCookie(ck)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// Seed 2 TV series: Bluey (will be allowlisted for kid) & Severance (hidden from kid)
	recS1 := doReq(ownerCookie, http.MethodPost, "/api/v1/tv", `{"title":"Bluey","year":2018,"initial_seasons":1,"eps_per_season":2}`)
	var s1 struct {
		ID       int64 `json:"id"`
		Episodes []struct {
			ID int64 `json:"id"`
		} `json:"episodes"`
	}
	_ = json.Unmarshal(recS1.Body.Bytes(), &s1)

	recS2 := doReq(ownerCookie, http.MethodPost, "/api/v1/tv", `{"title":"Severance","year":2022,"initial_seasons":1,"eps_per_season":2}`)
	var s2 struct {
		ID       int64 `json:"id"`
		Episodes []struct {
			ID int64 `json:"id"`
		} `json:"episodes"`
	}
	_ = json.Unmarshal(recS2.Body.Bytes(), &s2)

	// Date Bluey ep0 at today+3 (2026-12-18, INSIDE 7-day window) and ep1 at today+8 (2026-12-23, OUTSIDE window)
	_ = doReq(ownerCookie, http.MethodPatch, fmt.Sprintf("/api/v1/tv/%d/episodes/%d", s1.ID, s1.Episodes[0].ID), `{"name":"Keepy Uppy","air_date":"2026-12-18"}`)
	_ = doReq(ownerCookie, http.MethodPatch, fmt.Sprintf("/api/v1/tv/%d/episodes/%d", s1.ID, s1.Episodes[1].ID), `{"name":"Later Ep","air_date":"2026-12-23"}`)
	// Date Severance ep0 at today+2 (2026-12-17, INSIDE 7-day window)
	_ = doReq(ownerCookie, http.MethodPatch, fmt.Sprintf("/api/v1/tv/%d/episodes/%d", s2.ID, s2.Episodes[0].ID), `{"name":"Half Loop","air_date":"2026-12-17"}`)

	// Create 1 request by member and 1 request by kid (allowlisted first for the kid account)
	if rec := doReq(memberCookie, http.MethodPost, "/api/v1/requests", `{"media_type":"movie","title":"Arrival","year":2016}`); rec.Code != http.StatusCreated {
		t.Fatalf("member request: %d %s", rec.Code, rec.Body.String())
	}
	var kidInit struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(doReq(kidCookie, http.MethodGet, "/api/v1/auth/me", "").Body.Bytes(), &kidInit)
	if rec := doReq(ownerCookie, http.MethodPost, fmt.Sprintf("/api/v1/users/%d/allowlist", kidInit.ID), `{"media_type":"movie","tmdb_id":862,"title":"Toy Story","year":1995}`); rec.Code != http.StatusCreated {
		t.Fatalf("kid allowlist: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doReq(kidCookie, http.MethodPost, "/api/v1/requests", `{"media_type":"movie","tmdb_id":862,"title":"Toy Story","year":1995}`); rec.Code != http.StatusCreated {
		t.Fatalf("kid request: %d %s", rec.Code, rec.Body.String())
	}

	// 1. Owner gets full ops telemetry, brake_on=true, upcoming=2 (today+2 & today+3; today+8 excluded!), pending_all=2
	recOwner := doReq(ownerCookie, http.MethodGet, "/api/v1/dashboard/summary", "")
	if recOwner.Code != http.StatusOK {
		t.Fatalf("owner dashboard: %d %s", recOwner.Code, recOwner.Body.String())
	}
	var ownerBody map[string]any
	_ = json.Unmarshal(recOwner.Body.Bytes(), &ownerBody)
	ops, ok := ownerBody["ops"].(map[string]any)
	if !ok {
		t.Fatalf("owner missing ops: %s", recOwner.Body.String())
	}
	storage := ops["storage"].(map[string]any)
	if storage["brake_on"] != true {
		t.Fatalf("expected ops.storage.brake_on=true, got %#v", storage)
	}
	upcoming := ownerBody["upcoming"].(map[string]any)
	if int(upcoming["total"].(float64)) != 2 {
		t.Fatalf("expected 2 upcoming items in 7d window (excluding today+8), got %#v", upcoming)
	}
	reqs := ownerBody["requests"].(map[string]any)
	if int(reqs["pending_all"].(float64)) != 2 || int(reqs["pending_mine"].(float64)) != 0 {
		t.Fatalf("owner requests mismatch: %#v", reqs)
	}

	// 2. Member redacted: NO ops, NO modules, NO pending_all, pending_mine=1, raw body has no free_disk/staging/api_key
	recMem := doReq(memberCookie, http.MethodGet, "/api/v1/dashboard/summary", "")
	if recMem.Code != http.StatusOK {
		t.Fatalf("member dashboard: %d", recMem.Code)
	}
	rawMem := recMem.Body.String()
	for _, forbidden := range []string{"free_disk", "brake_on", "staging_dir", "api_key", "pending_all"} {
		if strings.Contains(rawMem, forbidden) {
			t.Fatalf("member dashboard leaked %q: %s", forbidden, rawMem)
		}
	}
	var memBody map[string]any
	_ = json.Unmarshal(recMem.Body.Bytes(), &memBody)
	if _, hasOps := memBody["ops"]; hasOps {
		t.Fatal("member must not receive ops")
	}
	if _, hasMod := memBody["modules"]; hasMod {
		t.Fatal("member must not receive modules")
	}
	if int(memBody["requests"].(map[string]any)["pending_mine"].(float64)) != 1 {
		t.Fatalf("member expected pending_mine=1, got %#v", memBody["requests"])
	}

	// 3. Kid with empty allowlist fails closed (0 library, 0 upcoming, own pending_mine=1)
	recKid0 := doReq(kidCookie, http.MethodGet, "/api/v1/dashboard/summary", "")
	var kidBody0 map[string]any
	_ = json.Unmarshal(recKid0.Body.Bytes(), &kidBody0)
	if int(kidBody0["library"].(map[string]any)["series"].(float64)) != 0 || int(kidBody0["upcoming"].(map[string]any)["total"].(float64)) != 0 {
		t.Fatalf("kid empty allowlist leaked data: %s", recKid0.Body.String())
	}

	// 4. Allowlist Bluey for kid -> kid sees 1 series & 1 upcoming (Keepy Uppy only!)
	var kidMe struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(doReq(kidCookie, http.MethodGet, "/api/v1/auth/me", "").Body.Bytes(), &kidMe)
	_ = doReq(ownerCookie, http.MethodPost, fmt.Sprintf("/api/v1/users/%d/title-allowlist", kidMe.ID), fmt.Sprintf(`{"title_id":%d}`, s1.ID))

	recKid1 := doReq(kidCookie, http.MethodGet, "/api/v1/dashboard/summary", "")
	var kidBody1 map[string]any
	_ = json.Unmarshal(recKid1.Body.Bytes(), &kidBody1)
	if int(kidBody1["library"].(map[string]any)["series"].(float64)) != 1 || int(kidBody1["upcoming"].(map[string]any)["total"].(float64)) != 1 {
		t.Fatalf("kid allowlisted dashboard mismatch: %s", recKid1.Body.String())
	}

	// 5. GET /api/v1/system/worker is now owner-only (A7) & GET /api/v1/requests is scoped for non-owners (A8)
	if rec := doReq(memberCookie, http.MethodGet, "/api/v1/system/worker", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("member GET /system/worker: got %d want 403", rec.Code)
	}
	if rec := doReq(kidCookie, http.MethodGet, "/api/v1/system/worker", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("kid GET /system/worker: got %d want 403", rec.Code)
	}
	var memReqs []map[string]any
	_ = json.Unmarshal(doReq(memberCookie, http.MethodGet, "/api/v1/requests", "").Body.Bytes(), &memReqs)
	if len(memReqs) != 1 || memReqs[0]["title"] != "Arrival" {
		t.Fatalf("member GET /requests leaked other user requests: %#v", memReqs)
	}
}
