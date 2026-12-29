package api_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestMemberRequestsToggleAndEnforcement(t *testing.T) {
	_, ts := newTestServer(t)
	cl, ownerCookies := setupOwnerClient(t, ts.URL)

	// 1. Fresh solo install defaults requests_for_members to false (admin-only).
	rGet := doAuthedJSON(t, cl, ownerCookies, http.MethodGet, ts.URL+"/api/v1/settings", "")
	var s1 map[string]any
	_ = json.NewDecoder(rGet.Body).Decode(&s1)
	_ = rGet.Body.Close()
	if rGet.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/settings status=%d", rGet.StatusCode)
	}
	if s1["requests_for_members"] != false {
		t.Fatalf("expected fresh install requests_for_members=false, got %v", s1["requests_for_members"])
	}

	// 2. Create a member account and explicitly set requests_for_members=false.
	rCreate := doAuthedJSON(t, cl, ownerCookies, http.MethodPost, ts.URL+"/api/v1/users",
		`{"username":"guest1","password":"GuestPassword123!","role":"member","weekly_quota":5}`)
	_ = rCreate.Body.Close()
	if rCreate.StatusCode != http.StatusCreated {
		t.Fatalf("create member user failed: %d", rCreate.StatusCode)
	}
	rOff := doAuthedJSON(t, cl, ownerCookies, http.MethodPatch, ts.URL+"/api/v1/settings",
		`{"requests_for_members":false}`)
	var sOff map[string]any
	_ = json.NewDecoder(rOff.Body).Decode(&sOff)
	_ = rOff.Body.Close()
	if rOff.StatusCode != http.StatusOK || sOff["requests_for_members"] != false {
		t.Fatalf("PATCH requests_for_members=false failed: %d %+v", rOff.StatusCode, sOff)
	}

	// Log in as member.
	rLogin, err := cl.Post(ts.URL+"/api/v1/auth/login", "application/json",
		strings.NewReader(`{"username":"guest1","password":"GuestPassword123!"}`))
	if err != nil {
		t.Fatal(err)
	}
	memberCookies := rLogin.Cookies()
	_ = rLogin.Body.Close()
	if rLogin.StatusCode != http.StatusOK {
		t.Fatalf("member login failed: %d", rLogin.StatusCode)
	}

	// 3. While disabled, non-admin POST /api/v1/requests is blocked with 403, while owner still succeeds.
	rBlocked := doAuthedJSON(t, cl, memberCookies, http.MethodPost, ts.URL+"/api/v1/requests",
		`{"title":"Dune","media_type":"movie","year":2021}`)
	_ = rBlocked.Body.Close()
	if rBlocked.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin request when disabled, got %d", rBlocked.StatusCode)
	}

	rOwnerReq := doAuthedJSON(t, cl, ownerCookies, http.MethodPost, ts.URL+"/api/v1/requests",
		`{"title":"Dune","media_type":"movie","year":2021}`)
	_ = rOwnerReq.Body.Close()
	if rOwnerReq.StatusCode != http.StatusCreated {
		t.Fatalf("expected owner request to still succeed, got %d", rOwnerReq.StatusCode)
	}

	// 4. Flip requests_for_members=true -> member can now submit requests cleanly.
	rOn := doAuthedJSON(t, cl, ownerCookies, http.MethodPatch, ts.URL+"/api/v1/settings",
		`{"requests_for_members":true}`)
	_ = rOn.Body.Close()
	if rOn.StatusCode != http.StatusOK {
		t.Fatalf("PATCH requests_for_members=true failed: %d", rOn.StatusCode)
	}

	rAllowed := doAuthedJSON(t, cl, memberCookies, http.MethodPost, ts.URL+"/api/v1/requests",
		`{"title":"Arrival","media_type":"movie","year":2016}`)
	_ = rAllowed.Body.Close()
	if rAllowed.StatusCode != http.StatusCreated {
		t.Fatalf("expected member request to succeed once enabled, got %d", rAllowed.StatusCode)
	}
}
