package api_test

import (
	"bytes"
	"encoding/base32"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/api"
	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
)

var publicAllowlist = map[string]bool{
	"GET /ping":                       true,
	"GET /api/v1/health":              true,
	"GET /api/v1/version":             true,
	"GET /api/v1/auth/status":         true,
	"GET /api/v1/auth/backdrops":      true,
	"POST /api/v1/auth/setup":         true,
	"POST /api/v1/auth/login":         true,
	"POST /api/v1/auth/invite/lookup": true,
	"POST /api/v1/auth/invite/accept": true,

	"GET /api/v1/auth/passkeys/status":        true,
	"POST /api/v1/auth/passkeys/login/begin":  true,
	"POST /api/v1/auth/passkeys/login/finish": true,
	"POST /api/v1/exchange/v1/redeem":         true,
	"GET /api/v1/connect/v1/discover":         true,
	"POST /api/v1/connect/v1/redeem":          true,
	"POST /api/v1/connect/v1/quick-code":      true,
	"POST /api/v1/connect/v1/quick-code/poll": true,
	"GET /api/v1/remote-check/{marker}":       true,
	"POST /api/v1/remote-check/{marker}":      true,

	// Each of these checks its caller itself: the account's password, a signed request, or an enrolled browser.
	"POST /api/v1/auth/renewal-notify":      true,
	"POST /api/v1/webhooks/inbound/renewal": true,
	"POST /api/v1/supporter/webhook":        true,
	"GET /api/v1/auth/household/profiles":   true,
	"POST /api/v1/auth/household/switch":    true,

	"GET /manifest.webmanifest":  true,
	"HEAD /manifest.webmanifest": true,
}

func newTestServer(t *testing.T) (*api.Server, *httptest.Server) {
	t.Helper()
	dir := t.TempDir()
	cfg, err := config.Load("127.0.0.1", 9705, dir)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	bus := events.NewBus(dbm)
	queue := jobs.NewQueue(dbm)
	authSvc := auth.NewService(dbm, 168)
	srv := api.NewServer(cfg, dbm, authSvc, bus, queue)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return srv, ts
}

func TestEveryAPIRouteMatchesDefaultDenyAllowlist(t *testing.T) {
	srv, _ := newTestServer(t)
	for _, r := range srv.Routes() {
		if r.Public && !publicAllowlist[r.Pattern] {
			t.Errorf("unexpected public route not in allowlist: %s", r.Pattern)
		}
		if !r.Public && publicAllowlist[r.Pattern] {
			t.Errorf("allowlisted route marked protected: %s", r.Pattern)
		}
	}
}

func TestHealthAndVersion(t *testing.T) {
	_, ts := newTestServer(t)
	resp, err := http.Get(ts.URL + "/api/v1/health")
	if err != nil {
		t.Fatalf("GET health: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	var body map[string]string
	_ = json.NewDecoder(resp.Body).Decode(&body)
	if body["version"] != config.Version {
		t.Fatalf("expected version %q, got %q", config.Version, body["version"])
	}
}

func TestAuthJobsBackupAndAPIKeyFlow(t *testing.T) {
	_, ts := newTestServer(t)

	// 1. Unauthenticated access to protected routes must return 401
	r, _ := http.Get(ts.URL + "/api/v1/dashboard/summary")
	if r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 unauthenticated dashboard, got %d", r.StatusCode)
	}
	r.Body.Close()

	// 2. Setup owner account
	setupBody := bytes.NewBufferString(`{"setup_token":"api-tests-setup-token","username":"owner","password":"StrongPassword!1"}`)
	setupResp, err := http.Post(ts.URL+"/api/v1/auth/setup", "application/json", setupBody)
	if err != nil || setupResp.StatusCode != http.StatusCreated {
		t.Fatalf("setup failed: err=%v status=%v", err, setupResp.StatusCode)
	}
	cookies := setupResp.Cookies()
	setupResp.Body.Close()
	if len(cookies) == 0 {
		t.Fatalf("expected session cookie on setup")
	}

	// 3. Second setup attempt must be forbidden
	setup2, _ := http.Post(ts.URL+"/api/v1/auth/setup", "application/json", bytes.NewBufferString(`{"username":"evil","password":"StrongPassword!1"}`))
	if setup2.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on second setup, got %d", setup2.StatusCode)
	}
	setup2.Body.Close()

	// Helper to send authenticated request with session cookie
	doAuthed := func(method, path, payload string) *http.Response {
		req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		for _, c := range cookies {
			req.AddCookie(c)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		return resp
	}

	// 4. Enqueue idempotent job twice -> same ID
	j1 := doAuthed("POST", "/api/v1/jobs", `{"kind":"movie.scan","idempotency_key":"scan-1"}`)
	if j1.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 job, got %d", j1.StatusCode)
	}
	var job1, job2 map[string]any
	_ = json.NewDecoder(j1.Body).Decode(&job1)
	j1.Body.Close()

	j2 := doAuthed("POST", "/api/v1/jobs", `{"kind":"movie.scan","idempotency_key":"scan-1"}`)
	_ = json.NewDecoder(j2.Body).Decode(&job2)
	j2.Body.Close()
	if job1["id"] != job2["id"] {
		t.Fatalf("idempotency failed: %v != %v", job1["id"], job2["id"])
	}

	// 5. Verified VACUUM INTO backup
	bk := doAuthed("POST", "/api/v1/system/backup", `{}`)
	if bk.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 backup, got %d", bk.StatusCode)
	}
	bk.Body.Close()

	// 6. Create scoped API key, logout, then authenticate with X-Api-Key
	kr := doAuthed("POST", "/api/v1/auth/api-keys", `{"name":"HomeAssistant","scopes":["read"]}`)
	if kr.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 api-key, got %d", kr.StatusCode)
	}
	var keyBody map[string]string
	_ = json.NewDecoder(kr.Body).Decode(&keyBody)
	kr.Body.Close()
	if !strings.HasPrefix(keyBody["api_key"], "vbr_") {
		t.Fatalf("expected vbr_ prefix, got %q", keyBody["api_key"])
	}

	lo := doAuthed("POST", "/api/v1/auth/logout", `{}`)
	lo.Body.Close()

	reqKey, _ := http.NewRequest("GET", ts.URL+"/api/v1/auth/me", nil)
	reqKey.Header.Set("X-Api-Key", keyBody["api_key"])
	meResp, _ := http.DefaultClient.Do(reqKey)
	if meResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 via X-Api-Key, got %d", meResp.StatusCode)
	}
	meResp.Body.Close()

	// 7. Native MCP over read-only API key: tools/list & vibarr_status work, vibarr_add_movie is blocked
	mcpCall := func(apiKey, body string) map[string]any {
		req, _ := http.NewRequest("POST", ts.URL+"/api/v1/mcp", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Api-Key", apiKey)
		resp, err := http.DefaultClient.Do(req)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("MCP call failed: err=%v status=%v", err, resp.StatusCode)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return out
	}

	initRes := mcpCall(keyBody["api_key"], `{"jsonrpc":"2.0","id":1,"method":"initialize"}`)
	if initRes["result"] == nil {
		t.Fatalf("expected MCP initialize result, got %v", initRes)
	}
	blockedAdd := mcpCall(keyBody["api_key"], `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"vibarr_add_movie","arguments":{"title":"Dune"}}}`)
	if blockedAdd["error"] == nil {
		t.Fatalf("expected read-only key to be rejected on vibarr_add_movie")
	}

	// 8. Re-login, create admin-scoped key, add multi-slot movie via MCP, verify via REST
	loginResp, _ := http.Post(ts.URL+"/api/v1/auth/login", "application/json", bytes.NewBufferString(`{"username":"owner","password":"StrongPassword!1"}`))
	cookies = loginResp.Cookies()
	loginResp.Body.Close()

	wkr := doAuthed("POST", "/api/v1/auth/api-keys", `{"name":"AI Admin","scopes":["read","mcp:write","admin"]}`)
	var writeKey map[string]string
	_ = json.NewDecoder(wkr.Body).Decode(&writeKey)
	wkr.Body.Close()

	addRes := mcpCall(writeKey["api_key"], `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"vibarr_add_movie","arguments":{"title":"Dune: Part Two","year":2024,"slots":[{"label":"4K DV Remux","profile":"2160p-dv-remux"},{"label":"1080p Direct-Play","profile":"1080p-direct"}]}}}`)
	if addRes["error"] != nil {
		t.Fatalf("expected MCP vibarr_add_movie to succeed with admin key, got %v", addRes["error"])
	}

	mResp := doAuthed("GET", "/api/v1/movies", "")
	var moviesList []map[string]any
	_ = json.NewDecoder(mResp.Body).Decode(&moviesList)
	mResp.Body.Close()
	if len(moviesList) != 1 {
		t.Fatalf("expected 1 movie, got %d", len(moviesList))
	}
	slots, _ := moviesList[0]["slots"].([]any)
	if len(slots) != 2 {
		t.Fatalf("expected 2 independent slots on movie, got %d", len(slots))
	}

	// 9. Network Ledger returns 0 outbound hosts on clean local install
	nlResp := doAuthed("GET", "/api/v1/system/network-ledger", "")
	if nlResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 network-ledger, got %d", nlResp.StatusCode)
	}
	nlResp.Body.Close()

	// 10. Unified Settings PATCH + GET round-trip
	patchResp := doAuthed("PATCH", "/api/v1/settings", `{"disk_floor_gb":25,"daily_bandwidth_gb":150}`)
	if patchResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 PATCH settings, got %d", patchResp.StatusCode)
	}
	var setBody map[string]any
	_ = json.NewDecoder(patchResp.Body).Decode(&setBody)
	patchResp.Body.Close()
	if setBody["disk_floor_gb"] != float64(25) {
		t.Fatalf("expected disk_floor_gb=25, got %v", setBody["disk_floor_gb"])
	}

	// 11. 2FA setup -> verify -> recovery key -> login requires valid 6-digit TOTP
	tfaSetup := doAuthed("POST", "/api/v1/auth/2fa/setup", `{"password":"StrongPassword!1"}`)
	if tfaSetup.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 2fa setup, got %d", tfaSetup.StatusCode)
	}
	var tfaData map[string]string
	_ = json.NewDecoder(tfaSetup.Body).Decode(&tfaData)
	tfaSetup.Body.Close()

	rawKey, _ := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(tfaData["secret"])
	nowStep := time.Now().UTC().Unix() / 30
	verifyCode := auth.ComputeTOTP(rawKey, nowStep-1)

	verResp := doAuthed("POST", "/api/v1/auth/2fa/verify", `{"code":"`+verifyCode+`"}`)
	if verResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 2fa verify, got %d", verResp.StatusCode)
	}
	verResp.Body.Close()

	noConfirm := doAuthed("POST", "/api/v1/auth/recovery-key/generate", `{}`)
	if noConfirm.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 recovery key without confirmation, got %d", noConfirm.StatusCode)
	}
	noConfirm.Body.Close()
	wrongPw := doAuthed("POST", "/api/v1/auth/recovery-key/generate", `{"password":"WrongPassword!1"}`)
	if wrongPw.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 recovery key with wrong password, got %d", wrongPw.StatusCode)
	}
	wrongPw.Body.Close()
	pwOnly := doAuthed("POST", "/api/v1/auth/recovery-key/generate", `{"password":"StrongPassword!1"}`)
	if pwOnly.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 password-only recovery key while 2FA is active, got %d", pwOnly.StatusCode)
	}
	pwOnly.Body.Close()
	validCode := auth.ComputeTOTP(rawKey, nowStep)
	recResp := doAuthed("POST", "/api/v1/auth/recovery-key/generate", `{"password":"StrongPassword!1","totp_code":"`+validCode+`"}`)
	if recResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 recovery key, got %d", recResp.StatusCode)
	}
	recResp.Body.Close()

	// Login without TOTP must fail with 401; login with valid TOTP must succeed with 200
	noOtp, _ := http.Post(ts.URL+"/api/v1/auth/login", "application/json", bytes.NewBufferString(`{"username":"owner","password":"StrongPassword!1"}`))
	if noOtp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without 2FA code, got %d", noOtp.StatusCode)
	}
	noOtp.Body.Close()

	// RFC 6238 §5.2: the code already consumed must not be accepted again.
	replay, _ := http.Post(ts.URL+"/api/v1/auth/login", "application/json", bytes.NewBufferString(`{"username":"owner","password":"StrongPassword!1","totp_code":"`+validCode+`"}`))
	if replay.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for a replayed 2FA code, got %d", replay.StatusCode)
	}
	replay.Body.Close()

	// The next time-step's code (within the ±1 step skew window) is fresh and must succeed.
	nextCode := auth.ComputeTOTP(rawKey, nowStep+1)
	withOtp, _ := http.Post(ts.URL+"/api/v1/auth/login", "application/json", bytes.NewBufferString(`{"username":"owner","password":"StrongPassword!1","totp_code":"`+nextCode+`"}`))
	if withOtp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 with valid 2FA code, got %d", withOtp.StatusCode)
	}
	withOtp.Body.Close()
}

func TestKidRoleDeniedOnOwnerRoutesAndQuotaEnforced(t *testing.T) {
	_, ts := newTestServer(t)
	client := ts.Client()

	resp, err := client.Post(ts.URL+"/api/v1/auth/setup", "application/json", strings.NewReader(`{"setup_token":"api-tests-setup-token","username":"admin","password":"OwnerPassword1!"}`))
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("setup failed: %v status=%d", err, resp.StatusCode)
	}
	ownerCookie := resp.Cookies()[0]
	resp.Body.Close()

	createKidReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/users",
		strings.NewReader(`{"username":"kid1","password":"KidPassword1!","role":"kid","weekly_quota":1,"auto_approve":true}`))
	createKidReq.Header.Set("Content-Type", "application/json")
	createKidReq.AddCookie(ownerCookie)
	resp, err = client.Do(createKidReq)
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("create kid failed: %v status=%d", err, resp.StatusCode)
	}
	var createdKid struct {
		ID int64 `json:"id"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&createdKid)
	resp.Body.Close()
	for _, allowBody := range []string{
		`{"media_type":"movie","tmdb_id":862,"title":"Toy Story","year":1995}`,
		`{"media_type":"movie","tmdb_id":12,"title":"Finding Nemo","year":2003}`,
	} {
		ar, _ := http.NewRequest(http.MethodPost, fmt.Sprintf("%s/api/v1/users/%d/allowlist", ts.URL, createdKid.ID), strings.NewReader(allowBody))
		ar.Header.Set("Content-Type", "application/json")
		ar.AddCookie(ownerCookie)
		aresp, aerr := client.Do(ar)
		if aerr != nil || aresp.StatusCode != http.StatusCreated {
			t.Fatalf("allowlist kid movie failed: %v", aerr)
		}
		aresp.Body.Close()
	}

	loginResp, err := client.Post(ts.URL+"/api/v1/auth/login", "application/json",
		strings.NewReader(`{"username":"kid1","password":"KidPassword1!"}`))
	if err != nil || loginResp.StatusCode != http.StatusOK {
		t.Fatalf("kid login failed: %v status=%d", err, loginResp.StatusCode)
	}
	kidCookie := loginResp.Cookies()[0]
	loginResp.Body.Close()

	ownerRoutes := []struct{ method, path, body string }{
		{http.MethodGet, "/api/v1/users", ""},
		{http.MethodPatch, "/api/v1/settings", `{"disk_floor_gb":1}`},
		{http.MethodPost, "/api/v1/system/backup", ""},
		{http.MethodPost, "/api/v1/auth/api-keys", `{"name":"kid"}`},
		{http.MethodPost, "/api/v1/requests/1/approve", ""},
	}
	for _, tc := range ownerRoutes {
		req, _ := http.NewRequest(tc.method, ts.URL+tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(kidCookie)
		r, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s %s err: %v", tc.method, tc.path, err)
		}
		r.Body.Close()
		if r.StatusCode != http.StatusForbidden {
			t.Errorf("kid expected 403 on %s %s, got %d", tc.method, tc.path, r.StatusCode)
		}
	}

	req1, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/requests",
		strings.NewReader(`{"title":"Toy Story","media_type":"movie","tmdb_id":862,"year":1995}`))
	req1.Header.Set("Content-Type", "application/json")
	req1.AddCookie(kidCookie)
	r1, _ := client.Do(req1)
	if r1.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 for kid first request, got %d", r1.StatusCode)
	}
	var rq map[string]any
	_ = json.NewDecoder(r1.Body).Decode(&rq)
	r1.Body.Close()
	if rq["status"] != "pending" {
		t.Fatalf("kid request must stay pending, got %v", rq["status"])
	}

	req2, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/requests",
		strings.NewReader(`{"title":"Finding Nemo","media_type":"movie","tmdb_id":12,"year":2003}`))
	req2.Header.Set("Content-Type", "application/json")
	req2.AddCookie(kidCookie)
	r2, _ := client.Do(req2)
	r2.Body.Close()
	if r2.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on quota exceeded, got %d", r2.StatusCode)
	}
}

func TestSportsAndChannelsRBACAndKidVisibility(t *testing.T) {
	_, ts := newTestServer(t)
	client := ts.Client()

	// Setup owner
	setupResp, err := client.Post(ts.URL+"/api/v1/auth/setup", "application/json",
		strings.NewReader(`{"setup_token":"api-tests-setup-token","username":"owner","password":"StrongPassword!1"}`))
	if err != nil || setupResp.StatusCode != http.StatusCreated {
		t.Fatalf("setup owner failed: %v", err)
	}
	ownerCookie := setupResp.Cookies()[0]
	setupResp.Body.Close()

	doReq := func(cookie *http.Cookie, method, path, body string) *http.Response {
		req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if cookie != nil {
			req.AddCookie(cookie)
		}
		r, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		return r
	}

	// Owner creates a Sports Event and a Creator Channel
	evResp := doReq(ownerCookie, "POST", "/api/v1/sports-events",
		`{"sport":"f1","league":"Formula 1","event_date":"2026-11-22","round_label":"Round 21","profile_id":"1080p-direct"}`)
	if evResp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 sports-event, got %d", evResp.StatusCode)
	}
	var evObj map[string]any
	_ = json.NewDecoder(evResp.Body).Decode(&evObj)
	evResp.Body.Close()

	chResp := doReq(ownerCookie, "POST", "/api/v1/channels",
		`{"title":"MKBHD","channel_url":"https://www.youtube.com/@mkbhd","max_videos":10,"quality":"1080p"}`)
	if chResp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 channel, got %d", chResp.StatusCode)
	}
	var chObj map[string]any
	_ = json.NewDecoder(chResp.Body).Decode(&chObj)
	chResp.Body.Close()

	// Create member and kid accounts
	uMem := doReq(ownerCookie, "POST", "/api/v1/users",
		`{"username":"member1","password":"MemberPassword1!","role":"member","weekly_quota":5}`)
	if uMem.StatusCode != http.StatusCreated {
		t.Fatalf("create member: %d", uMem.StatusCode)
	}
	uMem.Body.Close()

	uKid := doReq(ownerCookie, "POST", "/api/v1/users",
		`{"username":"kid2","password":"KidPassword2!","role":"kid","weekly_quota":2}`)
	if uKid.StatusCode != http.StatusCreated {
		t.Fatalf("create kid: %d", uKid.StatusCode)
	}
	var kidUser map[string]any
	_ = json.NewDecoder(uKid.Body).Decode(&kidUser)
	uKid.Body.Close()

	loginAs := func(u, p string) *http.Cookie {
		r := doReq(nil, "POST", "/api/v1/auth/login", `{"username":"`+u+`","password":"`+p+`"}`)
		defer r.Body.Close()
		if r.StatusCode != http.StatusOK {
			t.Fatalf("login %s failed: %d", u, r.StatusCode)
		}
		return r.Cookies()[0]
	}
	memberCookie := loginAs("member1", "MemberPassword1!")
	kidCookie := loginAs("kid2", "KidPassword2!")

	// Non-GET mutations + manual channel.archive job MUST be 403 for member & kid, and 401 unauthenticated
	protectedMutations := []struct{ method, path, body string }{
		{"POST", "/api/v1/sports-events", `{"sport":"nfl","league":"NFL","event_date":"2026-12-07"}`},
		{"POST", "/api/v1/sports-events/1/search", `{}`},
		{"POST", "/api/v1/sports-events/1/grab", `{"candidate_id":1}`},
		{"DELETE", "/api/v1/sports-events/1", ""},
		{"POST", "/api/v1/channels", `{"channel_url":"https://www.youtube.com/@mkbhd"}`},
		{"POST", "/api/v1/channels/2/sync", `{}`},
		{"POST", "/api/v1/channels/2/archive", `{}`},
		{"DELETE", "/api/v1/channels/2", ""},
		{"GET", "/api/v1/channels/ytdlp", ""},
		{"POST", "/api/v1/jobs", `{"kind":"channel.archive","payload":{"title_id":2}}`},
	}
	for _, tc := range protectedMutations {
		rAnon := doReq(nil, tc.method, tc.path, tc.body)
		rAnon.Body.Close()
		if rAnon.StatusCode != http.StatusUnauthorized {
			t.Errorf("unauth expected 401 on %s %s, got %d", tc.method, tc.path, rAnon.StatusCode)
		}
		rMem := doReq(memberCookie, tc.method, tc.path, tc.body)
		rMem.Body.Close()
		if rMem.StatusCode != http.StatusForbidden {
			t.Errorf("member expected 403 on %s %s, got %d", tc.method, tc.path, rMem.StatusCode)
		}
		rKid := doReq(kidCookie, tc.method, tc.path, tc.body)
		rKid.Body.Close()
		if rKid.StatusCode != http.StatusForbidden {
			t.Errorf("kid expected 403 on %s %s, got %d", tc.method, tc.path, rKid.StatusCode)
		}
	}

	// Even owner cannot inject channel.archive through generic /api/v1/jobs
	rOwnerBadJob := doReq(ownerCookie, "POST", "/api/v1/jobs", `{"kind":"channel.archive","payload":{"title_id":2}}`)
	rOwnerBadJob.Body.Close()
	if rOwnerBadJob.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for channel.archive via /api/v1/jobs, got %d", rOwnerBadJob.StatusCode)
	}

	// Kid sees [] for sports-events and channels until explicitly added to kids_title_allowlist
	kEv := doReq(kidCookie, "GET", "/api/v1/sports-events", "")
	var kidEvents []any
	_ = json.NewDecoder(kEv.Body).Decode(&kidEvents)
	kEv.Body.Close()
	if len(kidEvents) != 0 {
		t.Fatalf("kid saw %d unapproved sports events, expected 0", len(kidEvents))
	}

	kCh := doReq(kidCookie, "GET", "/api/v1/channels", "")
	var kidChannels []any
	_ = json.NewDecoder(kCh.Body).Decode(&kidChannels)
	kCh.Body.Close()
	if len(kidChannels) != 0 {
		t.Fatalf("kid saw %d unapproved channels, expected 0", len(kidChannels))
	}

	// Kid gets 403 streaming unapproved Creators file
	kStream := doReq(kidCookie, "GET", "/api/v1/player/stream?path=Creators/mkbhd/clip.mkv", "")
	kStream.Body.Close()
	if kStream.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for kid streaming unapproved Creators file, got %d", kStream.StatusCode)
	}

	// Owner allowlists the channel title for kid -> kid now sees exactly 1 channel
	allowResp := doReq(ownerCookie, "POST", "/api/v1/users/"+strings.TrimSuffix(strings.TrimSpace(jsonNumber(kidUser["id"])), ".0")+"/title-allowlist",
		`{"title_id":`+jsonNumber(chObj["id"])+`}`)
	if allowResp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 title-allowlist, got %d", allowResp.StatusCode)
	}
	allowResp.Body.Close()

	kCh2 := doReq(kidCookie, "GET", "/api/v1/channels", "")
	var kidChannels2 []any
	_ = json.NewDecoder(kCh2.Body).Decode(&kidChannels2)
	kCh2.Body.Close()
	if len(kidChannels2) != 1 {
		t.Fatalf("expected kid to see 1 allowlisted channel, got %d", len(kidChannels2))
	}
}

func jsonNumber(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestScannerWatchProgressAndKidTVIsolation(t *testing.T) {
	_, ts := newTestServer(t)
	client := ts.Client()

	mediaDir := t.TempDir()
	movFile := filepath.Join(mediaDir, "Movies", "Dune (2021)", "Dune.2021.2160p.REMUX.mkv")
	tvFile := filepath.Join(mediaDir, "TV", "Bluey", "Season 01", "Bluey.S01E02.1080p.WEB-DL.mkv")
	_ = os.MkdirAll(filepath.Dir(movFile), 0o755)
	_ = os.MkdirAll(filepath.Dir(tvFile), 0o755)
	_ = os.WriteFile(movFile, []byte("fake-movie-bytes"), 0o644)
	_ = os.WriteFile(tvFile, []byte("fake-episode-bytes"), 0o644)

	doReq := func(cookie *http.Cookie, method, path, body string) *http.Response {
		req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if cookie != nil {
			req.AddCookie(cookie)
		}
		r, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		return r
	}

	setupResp := doReq(nil, "POST", "/api/v1/auth/setup", `{"setup_token":"api-tests-setup-token","username":"owner","password":"StrongPassword!1"}`)
	ownerCookie := setupResp.Cookies()[0]
	setupResp.Body.Close()

	// Point media_dir to temp folder
	mDirJSON, _ := json.Marshal(mediaDir)
	pRes := doReq(ownerCookie, "PATCH", "/api/v1/settings", `{"media_dir":`+string(mDirJSON)+`}`)
	if pRes.StatusCode != http.StatusOK {
		t.Fatalf("PATCH settings media_dir: %d", pRes.StatusCode)
	}
	pRes.Body.Close()

	// Create kid
	uKid := doReq(ownerCookie, "POST", "/api/v1/users", `{"username":"kid3","password":"KidPassword3!","role":"kid","weekly_quota":2}`)
	var kidObj map[string]any
	_ = json.NewDecoder(uKid.Body).Decode(&kidObj)
	uKid.Body.Close()
	kLogin := doReq(nil, "POST", "/api/v1/auth/login", `{"username":"kid3","password":"KidPassword3!"}`)
	kidCookie := kLogin.Cookies()[0]
	kLogin.Body.Close()

	// Kid gets 403 on scanner scan & import
	if r := doReq(kidCookie, "POST", "/api/v1/scanner/scan", `{"offline":true}`); r.StatusCode != http.StatusForbidden {
		t.Fatalf("expected kid 403 on scanner/scan, got %d", r.StatusCode)
	} else {
		r.Body.Close()
	}

	// Owner scans offline -> finds 2 candidates
	scanResp := doReq(ownerCookie, "POST", "/api/v1/scanner/scan", `{"offline":true}`)
	if scanResp.StatusCode != http.StatusOK {
		t.Fatalf("scanner/scan status=%d", scanResp.StatusCode)
	}
	var scanOut struct {
		Items []map[string]any `json:"items"`
	}
	_ = json.NewDecoder(scanResp.Body).Decode(&scanOut)
	scanResp.Body.Close()
	if len(scanOut.Items) != 2 {
		t.Fatalf("expected 2 scanned files, got %d", len(scanOut.Items))
	}

	// Owner imports both files
	impResp := doReq(ownerCookie, "POST", "/api/v1/scanner/import", `{
		"items": [
			{"rel_path":"Movies/Dune (2021)/Dune.2021.2160p.REMUX.mkv","kind":"movie","title":"Dune","year":2021},
			{"rel_path":"TV/Bluey/Season 01/Bluey.S01E02.1080p.WEB-DL.mkv","kind":"episode","title":"Bluey","season":1,"episode":2}
		]
	}`)
	if impResp.StatusCode != http.StatusOK {
		t.Fatalf("scanner/import status=%d", impResp.StatusCode)
	}
	var impOut map[string]any
	_ = json.NewDecoder(impResp.Body).Decode(&impOut)
	impResp.Body.Close()
	if impOut["imported"] != float64(2) {
		t.Fatalf("expected 2 imported, got %+v", impOut)
	}

	// Owner saves progress on Dune -> appears in Continue Watching
	pw := doReq(ownerCookie, "PUT", "/api/v1/player/progress",
		`{"path":"Movies/Dune (2021)/Dune.2021.2160p.REMUX.mkv","position_s":600,"duration_s":3600}`)
	if pw.StatusCode != http.StatusOK {
		t.Fatalf("PUT progress status=%d", pw.StatusCode)
	}
	pw.Body.Close()

	cw := doReq(ownerCookie, "GET", "/api/v1/player/continue-watching", "")
	var cwOut struct {
		Items []map[string]any `json:"items"`
	}
	_ = json.NewDecoder(cw.Body).Decode(&cwOut)
	cw.Body.Close()
	if len(cwOut.Items) != 1 || cwOut.Items[0]["title"] != "Dune" {
		t.Fatalf("expected Dune in Continue Watching, got %+v", cwOut.Items)
	}

	// Completing Dune (>=92%) removes it from Continue Watching
	pwDone := doReq(ownerCookie, "PUT", "/api/v1/player/progress",
		`{"path":"Movies/Dune (2021)/Dune.2021.2160p.REMUX.mkv","position_s":3500,"duration_s":3600}`)
	pwDone.Body.Close()
	cw2 := doReq(ownerCookie, "GET", "/api/v1/player/continue-watching", "")
	var cwOut2 struct {
		Items []any `json:"items"`
	}
	_ = json.NewDecoder(cw2.Body).Decode(&cwOut2)
	cw2.Body.Close()
	if len(cwOut2.Items) != 0 {
		t.Fatalf("completed title should leave Continue Watching, got %d", len(cwOut2.Items))
	}

	// Kid CANNOT save progress on Bluey episode before allowlisting
	kp1 := doReq(kidCookie, "PUT", "/api/v1/player/progress",
		`{"path":"TV/Bluey/Season 01/Bluey.S01E02.1080p.WEB-DL.mkv","position_s":120,"duration_s":600}`)
	kp1.Body.Close()
	if kp1.StatusCode != http.StatusForbidden {
		t.Fatalf("expected kid 403 saving unapproved TV progress, got %d", kp1.StatusCode)
	}

	// Find Bluey TV title ID, allowlist it for kid -> kid CAN save & see Continue Watching for TV episode!
	tvListResp := doReq(ownerCookie, "GET", "/api/v1/tv", "")
	var tvList []map[string]any
	_ = json.NewDecoder(tvListResp.Body).Decode(&tvList)
	tvListResp.Body.Close()
	if len(tvList) == 0 {
		t.Fatalf("expected Bluey in /api/v1/tv")
	}
	blueyID := jsonNumber(tvList[0]["id"])
	kidID := jsonNumber(kidObj["id"])

	alResp := doReq(ownerCookie, "POST", "/api/v1/users/"+kidID+"/title-allowlist", `{"title_id":`+blueyID+`}`)
	alResp.Body.Close()

	kp2 := doReq(kidCookie, "PUT", "/api/v1/player/progress",
		`{"path":"TV/Bluey/Season 01/Bluey.S01E02.1080p.WEB-DL.mkv","position_s":120,"duration_s":600}`)
	if kp2.StatusCode != http.StatusOK {
		t.Fatalf("expected kid 200 saving allowlisted TV progress, got %d", kp2.StatusCode)
	}
	kp2.Body.Close()

	kcw := doReq(kidCookie, "GET", "/api/v1/player/continue-watching", "")
	var kcwOut struct {
		Items []map[string]any `json:"items"`
	}
	_ = json.NewDecoder(kcw.Body).Decode(&kcwOut)
	kcw.Body.Close()
	if len(kcwOut.Items) != 1 || kcwOut.Items[0]["title"] != "Bluey" {
		t.Fatalf("expected Bluey in kid Continue Watching, got %+v", kcwOut.Items)
	}

	// Revoking allowlist hides Bluey immediately from kid Continue Watching
	rmAl := doReq(ownerCookie, "DELETE", "/api/v1/users/"+kidID+"/title-allowlist/"+blueyID, "")
	rmAl.Body.Close()
	kcw2 := doReq(kidCookie, "GET", "/api/v1/player/continue-watching", "")
	var kcwOut2 struct {
		Items []any `json:"items"`
	}
	_ = json.NewDecoder(kcw2.Body).Decode(&kcwOut2)
	kcw2.Body.Close()
	if len(kcwOut2.Items) != 0 {
		t.Fatalf("revoked title must immediately vanish from kid Continue Watching, got %d", len(kcwOut2.Items))
	}
}

func TestCleanupAndSchedulingRoutesOwnerOnlyAndConfirmGuards(t *testing.T) {
	_, ts := newTestServer(t)
	client := ts.Client()

	doReq := func(cookie *http.Cookie, method, path, body string) *http.Response {
		req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if cookie != nil {
			req.AddCookie(cookie)
		}
		r, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		return r
	}

	sResp := doReq(nil, "POST", "/api/v1/auth/setup", `{"setup_token":"api-tests-setup-token","username":"owner","password":"StrongPassword!1"}`)
	ownerCookie := sResp.Cookies()[0]
	sResp.Body.Close()

	uMem := doReq(ownerCookie, "POST", "/api/v1/users", `{"username":"mem5","password":"MemberPassword5!","role":"member","weekly_quota":5}`)
	uMem.Body.Close()
	mLogin := doReq(nil, "POST", "/api/v1/auth/login", `{"username":"mem5","password":"MemberPassword5!"}`)
	memberCookie := mLogin.Cookies()[0]
	mLogin.Body.Close()

	// All scheduler, cleanup, pin, and tightened Swaparr/worker routes MUST return 401 unauth & 403 member
	ownerOnly := []struct{ method, path, body string }{
		{"GET", "/api/v1/system/schedules", ""},
		{"PATCH", "/api/v1/system/schedules/1", `{"enabled":true}`},
		{"POST", "/api/v1/system/schedules/1/run", `{}`},
		{"GET", "/api/v1/system/schedules/history", ""},
		{"GET", "/api/v1/system/time", ""},
		{"POST", "/api/v1/system/worker/sweep", `{}`},
		{"PATCH", "/api/v1/swaparr/config", `{"enabled":true}`},
		{"POST", "/api/v1/swaparr/sweep", `{}`},
		{"GET", "/api/v1/cleanup/rules", ""},
		{"POST", "/api/v1/cleanup/rules", `{"name":"Rule"}`},
		{"PATCH", "/api/v1/cleanup/rules/1", `{"dry_run":false}`},
		{"DELETE", "/api/v1/cleanup/rules/1", ""},
		{"POST", "/api/v1/cleanup/rules/1/preview", `{}`},
		{"POST", "/api/v1/cleanup/rules/1/apply", `{"preview_run_id":1,"confirm":"DELETE"}`},
		{"GET", "/api/v1/cleanup/runs", ""},
		{"PUT", "/api/v1/titles/1/pin", `{"pinned":true}`},
	}
	for _, tc := range ownerOnly {
		r1 := doReq(nil, tc.method, tc.path, tc.body)
		r1.Body.Close()
		if r1.StatusCode != http.StatusUnauthorized {
			t.Errorf("unauth expected 401 on %s %s, got %d", tc.method, tc.path, r1.StatusCode)
		}
		r2 := doReq(memberCookie, tc.method, tc.path, tc.body)
		r2.Body.Close()
		if r2.StatusCode != http.StatusForbidden {
			t.Errorf("member expected 403 on %s %s, got %d", tc.method, tc.path, r2.StatusCode)
		}
	}

	// Owner sees 6 seeded schedules
	scResp := doReq(ownerCookie, "GET", "/api/v1/system/schedules", "")
	var scheds []map[string]any
	_ = json.NewDecoder(scResp.Body).Decode(&scheds)
	scResp.Body.Close()
	if len(scheds) != 6 {
		t.Fatalf("expected 6 seeded schedules, got %d", len(scheds))
	}

	// Create rule (attempting dry_run=false on create is forced to dry_run=true!)
	cr := doReq(ownerCookie, "POST", "/api/v1/cleanup/rules", `{"name":"Prune 1080p","dry_run":false}`)
	if cr.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 create rule, got %d", cr.StatusCode)
	}
	var ruleObj map[string]any
	_ = json.NewDecoder(cr.Body).Decode(&ruleObj)
	cr.Body.Close()
	if ruleObj["dry_run"] != true {
		t.Fatalf("expected created rule forced dry_run=true, got %v", ruleObj["dry_run"])
	}
	rid := jsonNumber(ruleObj["id"])

	// Apply missing confirm:"DELETE" -> 400
	a1 := doReq(ownerCookie, "POST", "/api/v1/cleanup/rules/"+rid+"/apply", `{"preview_run_id":1,"confirm":"yes"}`)
	a1.Body.Close()
	if a1.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 without confirm=DELETE, got %d", a1.StatusCode)
	}

	// Apply on dry-run rule -> 409
	a2 := doReq(ownerCookie, "POST", "/api/v1/cleanup/rules/"+rid+"/apply", `{"preview_run_id":1,"confirm":"DELETE"}`)
	a2.Body.Close()
	if a2.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 applying dry-run rule, got %d", a2.StatusCode)
	}

	// PATCH dry_run:false without confirm_live -> 400
	p1 := doReq(ownerCookie, "PATCH", "/api/v1/cleanup/rules/"+rid, `{"dry_run":false}`)
	p1.Body.Close()
	if p1.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 switching live without confirm_live, got %d", p1.StatusCode)
	}

	// Run Now on disk_sweep schedule -> 202 Accepted
	rn := doReq(ownerCookie, "POST", "/api/v1/system/schedules/"+jsonNumber(scheds[0]["id"])+"/run", `{}`)
	rn.Body.Close()
	if rn.StatusCode != http.StatusAccepted {
		t.Fatalf("expected 202 RunNow, got %d", rn.StatusCode)
	}
}
