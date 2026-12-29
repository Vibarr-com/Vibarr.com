package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCalendarEndpointsRBACICSAndEpisodePatch(t *testing.T) {
	srv, _, _, ownerCookie, memberCookie, kidCookie, _ := setupMCPRBACServer(t)
	fixedNow := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	srv.Calendar().SetClock(func() time.Time { return fixedNow })
	srv.Hunt().SetClock(func() time.Time { return fixedNow })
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

	// 1. Unauthenticated -> 401 on all 3 new routes
	for _, tc := range [][3]string{
		{http.MethodGet, "/api/v1/calendar", ""},
		{http.MethodGet, "/api/v1/calendar.ics", ""},
		{http.MethodPatch, "/api/v1/tv/1/episodes/1", `{"air_date":"2026-12-20"}`},
	} {
		if rec := doReq(nil, tc[0], tc[1], tc[2]); rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s unauth: got %d want 401", tc[0], tc[1], rec.Code)
		}
	}

	// 2. Seed two TV series (one for kid allowlist, one hidden) + one Sports event
	recS1 := doReq(ownerCookie, http.MethodPost, "/api/v1/tv", `{"title":"Bluey","year":2018,"initial_seasons":1,"eps_per_season":2}`)
	if recS1.Code != http.StatusCreated {
		t.Fatalf("create tv1: %d %s", recS1.Code, recS1.Body.String())
	}
	var s1 struct {
		ID       int64 `json:"id"`
		Episodes []struct {
			ID int64 `json:"id"`
		} `json:"episodes"`
	}
	_ = json.Unmarshal(recS1.Body.Bytes(), &s1)

	recS2 := doReq(ownerCookie, http.MethodPost, "/api/v1/tv", `{"title":"Severance","year":2022,"initial_seasons":1,"eps_per_season":2}`)
	if recS2.Code != http.StatusCreated {
		t.Fatalf("create tv2: %d %s", recS2.Code, recS2.Body.String())
	}
	var s2 struct {
		ID       int64 `json:"id"`
		Episodes []struct {
			ID int64 `json:"id"`
		} `json:"episodes"`
	}
	_ = json.Unmarshal(recS2.Body.Bytes(), &s2)

	recEv := doReq(ownerCookie, http.MethodPost, "/api/v1/sports-events", `{"sport":"mma","league":"UFC","event_date":"2026-12-18","participants":"Main Event","round_label":"PPV"}`)
	if recEv.Code != http.StatusCreated {
		t.Fatalf("create event: %d %s", recEv.Code, recEv.Body.String())
	}

	// 3. PATCH /api/v1/tv/{id}/episodes/{epId} — RBAC & validation checks
	for _, ck := range []*http.Cookie{memberCookie, kidCookie} {
		rec := doReq(ck, http.MethodPatch, fmt.Sprintf("/api/v1/tv/%d/episodes/%d", s1.ID, s1.Episodes[0].ID), `{"air_date":"2026-12-20"}`)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("non-owner PATCH episode: got %d want 403", rec.Code)
		}
	}
	// Unknown field -> 400
	if rec := doReq(ownerCookie, http.MethodPatch, fmt.Sprintf("/api/v1/tv/%d/episodes/%d", s1.ID, s1.Episodes[0].ID), `{"air_date":"2026-12-20","status":"available"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field: got %d want 400", rec.Code)
	}
	// Trailing JSON token -> 400
	if rec := doReq(ownerCookie, http.MethodPatch, fmt.Sprintf("/api/v1/tv/%d/episodes/%d", s1.ID, s1.Episodes[0].ID), `{"air_date":"2026-12-20"} {"extra":1}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("trailing token: got %d want 400", rec.Code)
	}
	// Invalid date -> 400
	if rec := doReq(ownerCookie, http.MethodPatch, fmt.Sprintf("/api/v1/tv/%d/episodes/%d", s1.ID, s1.Episodes[0].ID), `{"air_date":"2026-02-30"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid date: got %d want 400", rec.Code)
	}
	// Cross-series mismatch -> 404
	if rec := doReq(ownerCookie, http.MethodPatch, fmt.Sprintf("/api/v1/tv/%d/episodes/%d", s2.ID, s1.Episodes[0].ID), `{"air_date":"2026-12-20"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("cross-series epId: got %d want 404", rec.Code)
	}

	// Valid updates: s1 ep0 future (2026-12-20), s2 ep0 aired (2026-12-10)
	if rec := doReq(ownerCookie, http.MethodPatch, fmt.Sprintf("/api/v1/tv/%d/episodes/%d", s1.ID, s1.Episodes[0].ID), `{"name":"Magic Xylophone; Part, 1","air_date":"2026-12-20"}`); rec.Code != http.StatusOK {
		t.Fatalf("valid PATCH s1 ep0: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doReq(ownerCookie, http.MethodPatch, fmt.Sprintf("/api/v1/tv/%d/episodes/%d", s2.ID, s2.Episodes[0].ID), `{"name":"Good News About Hell","air_date":"2026-12-10"}`); rec.Code != http.StatusOK {
		t.Fatalf("valid PATCH s2 ep0: %d %s", rec.Code, rec.Body.String())
	}

	// 4. Bad range / bad kind -> 400
	for _, q := range []string{
		"start=2026-12-01",
		"start=2026-12-20&end=2026-12-01",
		"start=2026-01-01&end=2026-05-01",
		"start=2026-12-01&end=2026-12-31&kind=movies",
	} {
		if rec := doReq(ownerCookie, http.MethodGet, "/api/v1/calendar?"+q, ""); rec.Code != http.StatusBadRequest {
			t.Fatalf("calendar ?%s: got %d want 400", q, rec.Code)
		}
		if rec := doReq(ownerCookie, http.MethodGet, "/api/v1/calendar.ics?"+q, ""); rec.Code != http.StatusBadRequest {
			t.Fatalf("calendar.ics ?%s: got %d want 400", q, rec.Code)
		}
	}

	// 5. Owner sees all 3 dated items (s1 ep0, s2 ep0, UFC event) + 2 undated eps
	recCal := doReq(ownerCookie, http.MethodGet, "/api/v1/calendar?start=2026-12-01&end=2026-12-31", "")
	if recCal.Code != http.StatusOK {
		t.Fatalf("owner GET calendar: %d %s", recCal.Code, recCal.Body.String())
	}
	var calResp struct {
		Today        string `json:"today"`
		AirDateGuard bool   `json:"air_date_guard"`
		UndatedCount int    `json:"undated_count"`
		Items        []struct {
			Kind           string `json:"kind"`
			Title          string `json:"title"`
			AirDateGuarded bool   `json:"air_date_guarded"`
		} `json:"items"`
	}
	_ = json.Unmarshal(recCal.Body.Bytes(), &calResp)
	if len(calResp.Items) != 3 || calResp.UndatedCount != 2 || !calResp.AirDateGuard || calResp.Today != "2026-12-15" {
		t.Fatalf("unexpected owner calendar: %+v", calResp)
	}

	// 6. Kid with empty allowlist sees 0 items and 0 undated (fail-closed) on BOTH JSON and ICS!
	recKid0 := doReq(kidCookie, http.MethodGet, "/api/v1/calendar?start=2026-12-01&end=2026-12-31", "")
	if recKid0.Code != http.StatusOK {
		t.Fatalf("kid GET calendar: %d", recKid0.Code)
	}
	var kidCal0 struct {
		UndatedCount int   `json:"undated_count"`
		Items        []any `json:"items"`
	}
	_ = json.Unmarshal(recKid0.Body.Bytes(), &kidCal0)
	if len(kidCal0.Items) != 0 || kidCal0.UndatedCount != 0 {
		t.Fatalf("kid empty allowlist leaked data: %+v", kidCal0)
	}
	recKidICS0 := doReq(kidCookie, http.MethodGet, "/api/v1/calendar.ics?start=2026-12-01&end=2026-12-31", "")
	if recKidICS0.Code != http.StatusOK || strings.Contains(recKidICS0.Body.String(), "BEGIN:VEVENT") {
		t.Fatalf("kid empty allowlist ICS leaked events: %d\n%s", recKidICS0.Code, recKidICS0.Body.String())
	}

	// Allowlist ONLY Bluey (s1) for kid -> kid sees ONLY Bluey's 1 dated ep + 1 undated ep (no Severance, no UFC)
	meRec := doReq(kidCookie, http.MethodGet, "/api/v1/auth/me", "")
	var kidMe struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(meRec.Body.Bytes(), &kidMe)
	allowRec := doReq(ownerCookie, http.MethodPost, fmt.Sprintf("/api/v1/users/%d/title-allowlist", kidMe.ID), fmt.Sprintf(`{"title_id":%d}`, s1.ID))
	if allowRec.Code != http.StatusCreated && allowRec.Code != http.StatusOK {
		t.Fatalf("allowlist kid title: %d %s", allowRec.Code, allowRec.Body.String())
	}
	recKid1 := doReq(kidCookie, http.MethodGet, "/api/v1/calendar?start=2026-12-01&end=2026-12-31", "")
	var kidCal1 struct {
		UndatedCount int `json:"undated_count"`
		Items        []struct {
			Title string `json:"title"`
		} `json:"items"`
	}
	_ = json.Unmarshal(recKid1.Body.Bytes(), &kidCal1)
	if len(kidCal1.Items) != 1 || kidCal1.Items[0].Title != "Bluey" || kidCal1.UndatedCount != 1 {
		t.Fatalf("kid allowlisted calendar mismatch: %+v", kidCal1)
	}

	// 7. ICS headers & content check
	recICS := doReq(ownerCookie, http.MethodGet, "/api/v1/calendar.ics?start=2026-12-01&end=2026-12-31", "")
	if recICS.Code != http.StatusOK {
		t.Fatalf("GET calendar.ics: %d", recICS.Code)
	}
	if ct := recICS.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/calendar") {
		t.Fatalf("unexpected Content-Type: %q", ct)
	}
	if cc := recICS.Header().Get("Cache-Control"); cc != "private, no-store" {
		t.Fatalf("unexpected Cache-Control: %q", cc)
	}
	if xcto := recICS.Header().Get("X-Content-Type-Options"); xcto != "nosniff" {
		t.Fatalf("unexpected X-Content-Type-Options: %q", xcto)
	}
	if !strings.Contains(recICS.Body.String(), "Magic Xylophone\\; Part\\, 1") {
		t.Fatalf("expected escaped episode name in ICS:\n%s", recICS.Body.String())
	}
}

func TestSettingsHardeningTypedBoolsPathMapsAndRedaction(t *testing.T) {
	srv, _, _, ownerCookie, memberCookie, kidCookie, _ := setupMCPRBACServer(t)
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

	// 1. Typed bool validation rejects string "false" (F11)
	for _, badBody := range []string{
		`{"auto_import_enabled":"false"}`,
		`{"air_date_guard":"true"}`,
		`{"auto_backup_enabled":1}`,
	} {
		if rec := doReq(ownerCookie, http.MethodPatch, "/api/v1/settings", badBody); rec.Code != http.StatusBadRequest {
			t.Fatalf("PATCH %s: got %d want 400", badBody, rec.Code)
		}
	}

	// 2. remote_path_maps validation rejects "/" and duplicates, normalizes trailing slashes (F12-F13)
	loc := filepath.Join(t.TempDir(), "staging")
	if rec := doReq(ownerCookie, http.MethodPatch, "/api/v1/settings", fmt.Sprintf(`{"remote_path_maps":[{"remote":"/","local":%q}]}`, loc)); rec.Code != http.StatusBadRequest {
		t.Fatalf("root remote map: got %d want 400", rec.Code)
	}
	if rec := doReq(ownerCookie, http.MethodPatch, "/api/v1/settings", fmt.Sprintf(`{"remote_path_maps":[{"remote":"/dl","local":%q},{"remote":"/dl/","local":%q}]}`, loc, loc)); rec.Code != http.StatusBadRequest {
		t.Fatalf("duplicate remote map: got %d want 400", rec.Code)
	}
	okPatch := doReq(ownerCookie, http.MethodPatch, "/api/v1/settings", fmt.Sprintf(`{"remote_path_maps":[{"remote":"/downloads/complete///","local":%q}],"auto_import_enabled":false}`, loc+string(filepath.Separator)))
	if okPatch.Code != http.StatusOK {
		t.Fatalf("valid settings patch: %d %s", okPatch.Code, okPatch.Body.String())
	}

	// 3. Partial PATCH of instance_name must NOT clobber remote_path_maps or auto_import_enabled
	if rec := doReq(ownerCookie, http.MethodPatch, "/api/v1/settings", `{"instance_name":"Vibarr Theater"}`); rec.Code != http.StatusOK {
		t.Fatalf("partial patch: %d %s", rec.Code, rec.Body.String())
	}
	ownerGet := doReq(ownerCookie, http.MethodGet, "/api/v1/settings", "")
	var ownerCfg map[string]any
	_ = json.Unmarshal(ownerGet.Body.Bytes(), &ownerCfg)
	if ownerCfg["auto_import_enabled"] != false {
		t.Fatalf("expected auto_import_enabled=false preserved, got %#v", ownerCfg["auto_import_enabled"])
	}
	mapsRaw, _ := ownerCfg["remote_path_maps"].([]any)
	if len(mapsRaw) != 1 {
		t.Fatalf("expected 1 normalized remote_path_map preserved, got %#v", ownerCfg["remote_path_maps"])
	}
	firstMap := mapsRaw[0].(map[string]any)
	if firstMap["remote"] != "/downloads/complete" || firstMap["local"] != filepath.Clean(loc) {
		t.Fatalf("expected normalized map stored, got %#v", firstMap)
	}

	// 4. Non-owner GET /api/v1/settings redacts host filesystem paths & caps (F14)
	for _, ck := range []*http.Cookie{memberCookie, kidCookie} {
		rec := doReq(ck, http.MethodGet, "/api/v1/settings", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("non-owner GET settings: %d", rec.Code)
		}
		var cfg map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &cfg)
		for _, secretKey := range []string{"staging_dir", "media_dir", "remote_path_maps", "disk_floor_gb", "daily_bandwidth_gb"} {
			if _, exists := cfg[secretKey]; exists {
				t.Fatalf("non-owner GET /api/v1/settings leaked %q: %#v", secretKey, cfg[secretKey])
			}
		}
		if cfg["instance_name"] != "Vibarr Theater" {
			t.Fatalf("non-owner should still see instance_name, got %#v", cfg["instance_name"])
		}
	}
}
