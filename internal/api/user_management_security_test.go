package api_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
)

func TestUserManagementSecurity(t *testing.T) {
	_, ts := newTestServer(t)
	cl, ownerCookies := setupOwnerClient(t, ts.URL)

	getMe := func(t *testing.T, cookies []*http.Cookie, apiKey string) (int, map[string]any) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/auth/me", nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range cookies {
			req.AddCookie(c)
		}
		if apiKey != "" {
			req.Header.Set("X-Api-Key", apiKey)
		}
		resp, err := cl.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var body map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&body)
		return resp.StatusCode, body
	}

	loginUser := func(t *testing.T, username, password string) []*http.Cookie {
		t.Helper()
		payload := fmt.Sprintf(`{"username":%q,"password":%q}`, username, password)
		resp, err := cl.Post(ts.URL+"/api/v1/auth/login", "application/json", strings.NewReader(payload))
		if err != nil {
			t.Fatalf("login %s: %v", username, err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			b, _ := io.ReadAll(resp.Body)
			t.Fatalf("login %s status=%d body=%s", username, resp.StatusCode, b)
		}
		return resp.Cookies()
	}

	doWithAPIKey := func(t *testing.T, apiKey, method, path, body string) *http.Response {
		t.Helper()
		var rdr io.Reader
		if body != "" {
			rdr = strings.NewReader(body)
		}
		req, err := http.NewRequest(method, ts.URL+path, rdr)
		if err != nil {
			t.Fatal(err)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("X-Api-Key", apiKey)
		resp, err := cl.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	// Fetch owner ID.
	ownerStatus, ownerMe := getMe(t, ownerCookies, "")
	if ownerStatus != http.StatusOK {
		t.Fatalf("owner /api/v1/auth/me = %d, want 200", ownerStatus)
	}
	ownerID := int64(ownerMe["id"].(float64))

	// Create a member and a kid account for role-based checks.
	createUser := func(t *testing.T, username, password, role string) int64 {
		t.Helper()
		payload := fmt.Sprintf(`{"username":%q,"password":%q,"role":%q}`, username, password, role)
		resp := doAuthedJSON(t, cl, ownerCookies, http.MethodPost, ts.URL+"/api/v1/users", payload)
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusCreated {
			b, _ := io.ReadAll(resp.Body)
			t.Fatalf("create %s (%s): status=%d body=%s", username, role, resp.StatusCode, b)
		}
		var u map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&u); err != nil {
			t.Fatalf("decode created user %s: %v", username, err)
		}
		return int64(u["id"].(float64))
	}

	memberID := createUser(t, "sec_member", "MemberPass123!", "member")
	_ = createUser(t, "sec_kid", "KidPass123!", "kid")

	memberCookies := loginUser(t, "sec_member", "MemberPass123!")
	kidCookies := loginUser(t, "sec_kid", "KidPass123!")

	// Create an admin-scoped API key for the owner.
	keyResp := doAuthedJSON(t, cl, ownerCookies, http.MethodPost, ts.URL+"/api/v1/auth/api-keys",
		fmt.Sprintf(`{"name":"sec-admin-key","scopes":[%q]}`, auth.ScopeAdmin))
	var keyBody map[string]any
	_ = json.NewDecoder(keyResp.Body).Decode(&keyBody)
	_ = keyResp.Body.Close()
	if keyResp.StatusCode != http.StatusCreated {
		t.Fatalf("create admin API key: status=%d body=%+v", keyResp.StatusCode, keyBody)
	}
	adminAPIKey := keyBody["api_key"].(string)

	// Confirm the admin API key works on a standard owner route.
	checkKeyResp := doWithAPIKey(t, adminAPIKey, http.MethodGet, "/api/v1/settings", "")
	_ = checkKeyResp.Body.Close()
	if checkKeyResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/settings with admin API key = %d, want 200", checkKeyResp.StatusCode)
	}

	t.Run("AuthorizationAndInteractiveSessionGates", func(t *testing.T) {
		protected := []struct {
			method string
			path   string
			body   string
		}{
			{http.MethodPost, "/api/v1/users/invites/revoke-all", `{}`},
			{http.MethodPost, fmt.Sprintf("/api/v1/users/%d/revoke-sessions", memberID), `{}`},
			{http.MethodPost, "/api/v1/users/invites", `{"role":"member","max_uses":1,"expires_hours":24}`},
			{http.MethodPatch, fmt.Sprintf("/api/v1/users/%d", memberID), `{"weekly_quota":10}`},
		}

		for _, ep := range protected {
			anonResp := doAuthedJSON(t, cl, nil, ep.method, ts.URL+ep.path, ep.body)
			_ = anonResp.Body.Close()
			if anonResp.StatusCode != http.StatusUnauthorized {
				t.Errorf("anonymous %s %s = %d, want 401", ep.method, ep.path, anonResp.StatusCode)
			}

			memResp := doAuthedJSON(t, cl, memberCookies, ep.method, ts.URL+ep.path, ep.body)
			_ = memResp.Body.Close()
			if memResp.StatusCode != http.StatusForbidden {
				t.Errorf("member %s %s = %d, want 403", ep.method, ep.path, memResp.StatusCode)
			}

			kidResp := doAuthedJSON(t, cl, kidCookies, ep.method, ts.URL+ep.path, ep.body)
			_ = kidResp.Body.Close()
			if kidResp.StatusCode != http.StatusForbidden {
				t.Errorf("kid %s %s = %d, want 403", ep.method, ep.path, kidResp.StatusCode)
			}
		}

		interactiveOnly := []struct {
			method string
			path   string
			body   string
		}{
			{http.MethodPost, fmt.Sprintf("/api/v1/users/%d/revoke-sessions", memberID), `{}`},
			{http.MethodPost, "/api/v1/users/invites/revoke-all", `{}`},
		}
		for _, ep := range interactiveOnly {
			resp := doWithAPIKey(t, adminAPIKey, ep.method, ep.path, ep.body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusForbidden {
				t.Errorf("owner API key %s %s = %d, want 403", ep.method, ep.path, resp.StatusCode)
			}
		}
	})

	t.Run("InviteSecurityAndPermissionTransfer", func(t *testing.T) {
		invalidPayloads := []struct {
			name string
			body string
		}{
			{"role_owner", `{"role":"owner","max_uses":1,"expires_hours":24}`},
			{"kid_auto_approve", `{"role":"kid","auto_approve":true,"max_rating":"G"}`},
			{"max_streams_neg", `{"role":"member","max_streams":-1}`},
			{"max_streams_high", `{"role":"member","max_streams":9}`},
			{"weekly_quota_neg", `{"role":"member","weekly_quota":-1}`},
			{"weekly_quota_high", `{"role":"member","weekly_quota":501}`},
			{"account_expires_neg", `{"role":"member","account_expires_days":-1}`},
			{"account_expires_high", `{"role":"member","account_expires_days":4000}`},
			{"quota_period_yearly", `{"role":"member","quota_period":"yearly"}`},
		}
		for _, tc := range invalidPayloads {
			resp := doAuthedJSON(t, cl, ownerCookies, http.MethodPost, ts.URL+"/api/v1/users/invites", tc.body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusBadRequest {
				t.Errorf("invalid invite %s = %d, want 400", tc.name, resp.StatusCode)
			}
		}

		// Valid invite transferring all 5 permissions.
		invResp := doAuthedJSON(t, cl, ownerCookies, http.MethodPost, ts.URL+"/api/v1/users/invites",
			`{"label":"Full Perms","role":"member","can_stream_ondemand":true,"can_download":true,"max_streams":3,"quota_period":"daily","account_expires_days":30,"max_uses":1,"expires_hours":24}`)
		var invBody map[string]any
		_ = json.NewDecoder(invResp.Body).Decode(&invBody)
		_ = invResp.Body.Close()
		if invResp.StatusCode != http.StatusCreated {
			t.Fatalf("create valid invite = %d body=%+v, want 201", invResp.StatusCode, invBody)
		}
		code := invBody["code"].(string)

		acceptPayload := fmt.Sprintf(`{"code":%q,"username":"invited_member","password":"InvitedPass123!"}`, code)
		accResp, err := cl.Post(ts.URL+"/api/v1/auth/invite/accept", "application/json", strings.NewReader(acceptPayload))
		if err != nil {
			t.Fatalf("accept invite: %v", err)
		}
		accCookies := accResp.Cookies()
		var accBody map[string]any
		_ = json.NewDecoder(accResp.Body).Decode(&accBody)
		_ = accResp.Body.Close()
		if accResp.StatusCode != http.StatusCreated {
			t.Fatalf("accept invite = %d body=%+v, want 201", accResp.StatusCode, accBody)
		}

		meStatus, me := getMe(t, accCookies, "")
		if meStatus != http.StatusOK {
			t.Fatalf("invited user /api/v1/auth/me = %d, want 200", meStatus)
		}
		if me["can_stream_ondemand"] != true {
			t.Errorf("can_stream_ondemand = %v, want true", me["can_stream_ondemand"])
		}
		if me["can_download"] != true {
			t.Errorf("can_download = %v, want true", me["can_download"])
		}
		if got, ok := me["max_streams"].(float64); !ok || int(got) != 3 {
			t.Errorf("max_streams = %v, want 3", me["max_streams"])
		}
		if me["quota_period"] != "daily" {
			t.Errorf("quota_period = %v, want daily", me["quota_period"])
		}
		rawExp, _ := me["expires_at"].(string)
		if rawExp == "" {
			t.Fatalf("expected non-empty expires_at, got empty")
		}
		expTime, err := time.Parse(time.RFC3339, rawExp)
		if err != nil {
			t.Fatalf("parse expires_at %q: %v", rawExp, err)
		}
		untilExp := time.Until(expTime)
		if untilExp < 29*24*time.Hour || untilExp > 31*24*time.Hour {
			t.Errorf("expires_at %s is %v from now, want ~30 days", rawExp, untilExp)
		}

		// Create two active invites, revoke all, and confirm lookup and accept fail.
		var codes []string
		for i := 0; i < 2; i++ {
			r := doAuthedJSON(t, cl, ownerCookies, http.MethodPost, ts.URL+"/api/v1/users/invites",
				fmt.Sprintf(`{"label":"Batch %d","role":"member","max_uses":2,"expires_hours":24}`, i))
			var b map[string]any
			_ = json.NewDecoder(r.Body).Decode(&b)
			_ = r.Body.Close()
			if r.StatusCode != http.StatusCreated {
				t.Fatalf("create batch invite %d = %d", i, r.StatusCode)
			}
			codes = append(codes, b["code"].(string))
		}

		revAll := doAuthedJSON(t, cl, ownerCookies, http.MethodPost, ts.URL+"/api/v1/users/invites/revoke-all", `{}`)
		var revAllBody map[string]any
		_ = json.NewDecoder(revAll.Body).Decode(&revAllBody)
		_ = revAll.Body.Close()
		if revAll.StatusCode != http.StatusOK {
			t.Fatalf("POST /api/v1/users/invites/revoke-all = %d body=%+v, want 200", revAll.StatusCode, revAllBody)
		}
		if revoked, ok := revAllBody["revoked"].(float64); !ok || int(revoked) < 2 {
			t.Errorf("revoked count = %v, want >= 2", revAllBody["revoked"])
		}

		for _, c := range codes {
			lr, err := cl.Post(ts.URL+"/api/v1/auth/invite/lookup", "application/json",
				strings.NewReader(fmt.Sprintf(`{"code":%q}`, c)))
			if err != nil {
				t.Fatal(err)
			}
			_ = lr.Body.Close()
			if lr.StatusCode != http.StatusNotFound && lr.StatusCode != http.StatusGone {
				t.Errorf("lookup revoked invite = %d, want 404 or 410", lr.StatusCode)
			}

			ar, err := cl.Post(ts.URL+"/api/v1/auth/invite/accept", "application/json",
				strings.NewReader(fmt.Sprintf(`{"code":%q,"username":"late_user","password":"LateUserPass123!"}`, c)))
			if err != nil {
				t.Fatal(err)
			}
			_ = ar.Body.Close()
			if ar.StatusCode != http.StatusNotFound && ar.StatusCode != http.StatusGone {
				t.Errorf("accept revoked invite = %d, want 404 or 410", ar.StatusCode)
			}
		}
	})

	t.Run("SessionAndDeviceRevocation", func(t *testing.T) {
		// Verify member session works before revocation.
		if st, _ := getMe(t, memberCookies, ""); st != http.StatusOK {
			t.Fatalf("member /api/v1/auth/me before revoke = %d, want 200", st)
		}

		// Owner revokes member sessions -> member cookie immediately gets 401.
		revMem := doAuthedJSON(t, cl, ownerCookies, http.MethodPost,
			fmt.Sprintf("%s/api/v1/users/%d/revoke-sessions", ts.URL, memberID), `{}`)
		_ = revMem.Body.Close()
		if revMem.StatusCode != http.StatusOK {
			t.Fatalf("revoke member sessions = %d, want 200", revMem.StatusCode)
		}
		if st, _ := getMe(t, memberCookies, ""); st != http.StatusUnauthorized {
			t.Fatalf("member /api/v1/auth/me after revoke = %d, want 401", st)
		}

		// Create a second owner session and confirm both owner cookies work.
		secondOwnerCookies := loginUser(t, "owner", "SuperStrongPassword1!")
		if st, _ := getMe(t, ownerCookies, ""); st != http.StatusOK {
			t.Fatalf("primary owner session before self-revoke = %d, want 200", st)
		}
		if st, _ := getMe(t, secondOwnerCookies, ""); st != http.StatusOK {
			t.Fatalf("secondary owner session before self-revoke = %d, want 200", st)
		}

		// Owner revokes own sessions -> current session stays valid (200), second session gets 401.
		revSelf := doAuthedJSON(t, cl, ownerCookies, http.MethodPost,
			fmt.Sprintf("%s/api/v1/users/%d/revoke-sessions", ts.URL, ownerID), `{}`)
		_ = revSelf.Body.Close()
		if revSelf.StatusCode != http.StatusOK {
			t.Fatalf("revoke self sessions = %d, want 200", revSelf.StatusCode)
		}
		if st, _ := getMe(t, ownerCookies, ""); st != http.StatusOK {
			t.Fatalf("current owner session after self-revoke = %d, want 200", st)
		}
		if st, _ := getMe(t, secondOwnerCookies, ""); st != http.StatusUnauthorized {
			t.Fatalf("second owner session after self-revoke = %d, want 401", st)
		}
	})

	t.Run("LastOwnerProtection", func(t *testing.T) {
		demoteResp := doAuthedJSON(t, cl, ownerCookies, http.MethodPatch,
			fmt.Sprintf("%s/api/v1/users/%d", ts.URL, ownerID), `{"role":"member"}`)
		_ = demoteResp.Body.Close()
		if demoteResp.StatusCode != http.StatusBadRequest && demoteResp.StatusCode != http.StatusConflict {
			t.Errorf("demote sole owner = %d, want 400 or 409", demoteResp.StatusCode)
		}

		disableResp := doAuthedJSON(t, cl, ownerCookies, http.MethodPatch,
			fmt.Sprintf("%s/api/v1/users/%d", ts.URL, ownerID), `{"disabled":true}`)
		_ = disableResp.Body.Close()
		if disableResp.StatusCode != http.StatusBadRequest && disableResp.StatusCode != http.StatusConflict {
			t.Errorf("disable sole owner = %d, want 400 or 409", disableResp.StatusCode)
		}

		st, me := getMe(t, ownerCookies, "")
		if st != http.StatusOK || me["role"] != "owner" || me["disabled"] == true {
			t.Fatalf("sole owner state altered after rejected updates: status=%d me=%+v", st, me)
		}
	})

	t.Run("APIKeyCannotMintOwnerAndRevokeKillsKeys", func(t *testing.T) {
		keyResp := doAuthedJSON(t, cl, ownerCookies, http.MethodPost, ts.URL+"/api/v1/auth/api-keys",
			`{"name":"sec-test-admin","scopes":["admin"]}`)
		var keyBody map[string]any
		_ = json.NewDecoder(keyResp.Body).Decode(&keyBody)
		_ = keyResp.Body.Close()
		if keyResp.StatusCode != http.StatusCreated {
			t.Fatalf("create admin API key = %d body=%+v", keyResp.StatusCode, keyBody)
		}
		adminKey, _ := keyBody["api_key"].(string)
		if adminKey == "" {
			t.Fatalf("missing key in response: %+v", keyBody)
		}

		// Admin API key must NOT be able to create an owner account.
		createResp := doWithAPIKey(t, adminKey, http.MethodPost, "/api/v1/users",
			`{"username":"rogueowner","password":"RoguePassword123!","role":"owner"}`)
		_ = createResp.Body.Close()
		if createResp.StatusCode != http.StatusForbidden {
			t.Fatalf("admin API key creating owner = %d, want 403", createResp.StatusCode)
		}

		// Admin API key must NOT be able to promote a member to owner.
		promoteResp := doWithAPIKey(t, adminKey, http.MethodPatch, fmt.Sprintf("/api/v1/users/%d", memberID),
			`{"role":"owner"}`)
		_ = promoteResp.Body.Close()
		if promoteResp.StatusCode != http.StatusForbidden {
			t.Fatalf("admin API key promoting member to owner = %d, want 403", promoteResp.StatusCode)
		}

		// Create a second owner (with interactive session), mint an API key for them, then revoke their sessions -> key must be invalidated.
		secResp := doAuthedJSON(t, cl, ownerCookies, http.MethodPost, ts.URL+"/api/v1/users",
			`{"username":"owner2","password":"SecondOwnerPass123!","role":"owner"}`)
		var secBody map[string]any
		_ = json.NewDecoder(secResp.Body).Decode(&secBody)
		_ = secResp.Body.Close()
		if secResp.StatusCode != http.StatusCreated {
			t.Fatalf("create second owner = %d body=%+v", secResp.StatusCode, secBody)
		}
		owner2ID := int64(secBody["id"].(float64))
		owner2Cookies := loginUser(t, "owner2", "SecondOwnerPass123!")

		k2Resp := doAuthedJSON(t, cl, owner2Cookies, http.MethodPost, ts.URL+"/api/v1/auth/api-keys",
			`{"name":"owner2-key","scopes":["admin"]}`)
		var k2Body map[string]any
		_ = json.NewDecoder(k2Resp.Body).Decode(&k2Body)
		_ = k2Resp.Body.Close()
		if k2Resp.StatusCode != http.StatusCreated {
			t.Fatalf("create owner2 API key = %d body=%+v", k2Resp.StatusCode, k2Body)
		}
		owner2Key, _ := k2Body["api_key"].(string)
		if st, _ := getMe(t, nil, owner2Key); st != http.StatusOK {
			t.Fatalf("owner2 API key before revoke = %d, want 200", st)
		}

		revResp := doAuthedJSON(t, cl, ownerCookies, http.MethodPost,
			fmt.Sprintf("%s/api/v1/users/%d/revoke-sessions", ts.URL, owner2ID), `{}`)
		_ = revResp.Body.Close()
		if revResp.StatusCode != http.StatusOK {
			t.Fatalf("revoke owner2 sessions = %d, want 200", revResp.StatusCode)
		}
		if st, _ := getMe(t, nil, owner2Key); st != http.StatusUnauthorized {
			t.Fatalf("owner2 API key after revoke-sessions = %d, want 401", st)
		}
	})
}
