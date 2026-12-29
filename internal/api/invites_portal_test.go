package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
)

func TestInvitesAtomicRedemptionKidSafeAndPortalIsolation(t *testing.T) {
	_, ts := newTestServer(t)
	cl, ownerCookies := setupOwnerClient(t, ts.URL)

	// 1. Invite creation security guards: never allow role=owner, never allow kid + auto_approve=true
	rBadOwner := doAuthedJSON(t, cl, ownerCookies, http.MethodPost, ts.URL+"/api/v1/users/invites",
		`{"role":"owner","max_uses":1,"expires_hours":24}`)
	_ = rBadOwner.Body.Close()
	if rBadOwner.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for owner invite, got %d", rBadOwner.StatusCode)
	}
	rBadKid := doAuthedJSON(t, cl, ownerCookies, http.MethodPost, ts.URL+"/api/v1/users/invites",
		`{"role":"kid","auto_approve":true,"max_rating":"G"}`)
	_ = rBadKid.Body.Close()
	if rBadKid.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for kid invite with auto_approve=true, got %d", rBadKid.StatusCode)
	}

	// 2. Create a single-use external member invite
	rInv := doAuthedJSON(t, cl, ownerCookies, http.MethodPost, ts.URL+"/api/v1/users/invites",
		`{"label":"Friend Invite","email":"friend@example.com","role":"member","weekly_quota":4,"auto_approve":false,"max_uses":1,"expires_hours":48}`)
	var invResp map[string]any
	_ = json.NewDecoder(rInv.Body).Decode(&invResp)
	_ = rInv.Body.Close()
	if rInv.StatusCode != http.StatusCreated {
		t.Fatalf("create invite failed: %d %+v", rInv.StatusCode, invResp)
	}
	code := invResp["code"].(string)
	joinURL := invResp["join_url"].(string)
	if len(code) < 16 || !strings.Contains(joinURL, "/#join/"+code) {
		t.Fatalf("unexpected code/join_url: %q / %q", code, joinURL)
	}

	// 3. Public lookup returns ONLY safe preview fields
	rLook, err := cl.Post(ts.URL+"/api/v1/auth/invite/lookup", "application/json",
		strings.NewReader(fmt.Sprintf(`{"code":%q}`, code)))
	if err != nil {
		t.Fatal(err)
	}
	var lookBody map[string]any
	_ = json.NewDecoder(rLook.Body).Decode(&lookBody)
	_ = rLook.Body.Close()
	if rLook.StatusCode != http.StatusOK || lookBody["valid"] != true || lookBody["role"] != "member" {
		t.Fatalf("invite lookup failed: %d %+v", rLook.StatusCode, lookBody)
	}

	// 4. Reject unknown fields in accept body (e.g. smuggling role:"owner")
	rSmuggle, _ := cl.Post(ts.URL+"/api/v1/auth/invite/accept", "application/json",
		strings.NewReader(fmt.Sprintf(`{"code":%q,"username":"sneaky","password":"ValidPassword1!","role":"owner"}`, code)))
	_ = rSmuggle.Body.Close()
	if rSmuggle.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 when smuggling extra role field, got %d", rSmuggle.StatusCode)
	}

	// 5. Duplicate username (case-insensitive "OWNER") returns 409 and MUST NOT burn the invite use!
	rDup, _ := cl.Post(ts.URL+"/api/v1/auth/invite/accept", "application/json",
		strings.NewReader(fmt.Sprintf(`{"code":%q,"username":"OWNER","password":"ValidPassword1!"}`, code)))
	_ = rDup.Body.Close()
	if rDup.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 for case-insensitive duplicate username, got %d", rDup.StatusCode)
	}

	// 6. Concurrent redemption race: 6 goroutines redeem the same max_uses=1 invite -> exactly 1 wins (201), 5 get 404!
	var wg sync.WaitGroup
	codes := make([]int, 6)
	var winnerCookies []*http.Cookie
	var cMu sync.Mutex
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			payload := fmt.Sprintf(`{"code":%q,"username":"friend_%d","password":"StrongPassword%d!"}`, code, idx, idx)
			resp, err := cl.Post(ts.URL+"/api/v1/auth/invite/accept", "application/json", strings.NewReader(payload))
			if err != nil {
				return
			}
			codes[idx] = resp.StatusCode
			if resp.StatusCode == http.StatusCreated {
				cMu.Lock()
				winnerCookies = resp.Cookies()
				cMu.Unlock()
			}
			_ = resp.Body.Close()
		}(i)
	}
	wg.Wait()
	won, gone := 0, 0
	for _, sc := range codes {
		if sc == http.StatusCreated {
			won++
		} else if sc == http.StatusNotFound {
			gone++
		}
	}
	if won != 1 || gone != 5 || len(winnerCookies) == 0 {
		t.Fatalf("expected 1 winner (201) + 5 exhausted (404), got statuses=%v", codes)
	}

	// 7. Strict Request-Only Portal isolation for the newly joined external member!
	adminOnly := []string{
		"/api/v1/downloads/live",
		"/api/v1/swaparr/config",
		"/api/v1/swaparr/strikes",
		"/api/v1/queue-guard/config",
		"/api/v1/queue-guard/strikes",
		"/api/v1/indexers/presets",
		"/api/v1/system/hosting",
		"/api/v1/system/network-ledger",
		"/api/v1/users/invites",
	}
	for _, ep := range adminOnly {
		r := doAuthedJSON(t, cl, winnerCookies, http.MethodGet, ts.URL+ep, "")
		_ = r.Body.Close()
		if r.StatusCode != http.StatusForbidden {
			t.Fatalf("external member should get 403 on %s, got %d", ep, r.StatusCode)
		}
	}

	// GET /api/v1/settings for external member must NOT expose auth_mode, staging_dir, media_dir, timezone, or auto_backup_enabled
	rSet := doAuthedJSON(t, cl, winnerCookies, http.MethodGet, ts.URL+"/api/v1/settings", "")
	var mSet map[string]any
	_ = json.NewDecoder(rSet.Body).Decode(&mSet)
	_ = rSet.Body.Close()
	for _, forbidden := range []string{"auth_mode", "staging_dir", "media_dir", "timezone", "auto_backup_enabled", "disk_floor_gb"} {
		if _, leaked := mSet[forbidden]; leaked {
			t.Fatalf("GET /api/v1/settings leaked admin field %q to external member: %+v", forbidden, mSet)
		}
	}

	// 8. Kid-Safe invite redeems with role="kid", auto_approve=false, max_rating="G"
	rKidInv := doAuthedJSON(t, cl, ownerCookies, http.MethodPost, ts.URL+"/api/v1/users/invites",
		`{"label":"Kid Account","role":"kid","max_rating":"G","weekly_quota":3,"max_uses":1,"expires_hours":24}`)
	var kidInvResp map[string]any
	_ = json.NewDecoder(rKidInv.Body).Decode(&kidInvResp)
	_ = rKidInv.Body.Close()
	kidCode := kidInvResp["code"].(string)

	rKidJoin, _ := cl.Post(ts.URL+"/api/v1/auth/invite/accept", "application/json",
		strings.NewReader(fmt.Sprintf(`{"code":%q,"username":"kiddo","password":"KidPassword123!"}`, kidCode)))
	var kidJoinBody map[string]any
	_ = json.NewDecoder(rKidJoin.Body).Decode(&kidJoinBody)
	_ = rKidJoin.Body.Close()
	if rKidJoin.StatusCode != http.StatusCreated {
		t.Fatalf("kid invite accept failed: %d %+v", rKidJoin.StatusCode, kidJoinBody)
	}
	ku := kidJoinBody["user"].(map[string]any)
	if ku["role"] != "kid" || ku["auto_approve"] != false || ku["max_rating"] != "G" {
		t.Fatalf("unexpected kid user from invite: %+v", ku)
	}

	// 9. Revoking an invite causes lookup to return uniform 404
	rInv2 := doAuthedJSON(t, cl, ownerCookies, http.MethodPost, ts.URL+"/api/v1/users/invites",
		`{"label":"Revoke Me","role":"member","max_uses":5,"expires_hours":24}`)
	var inv2Resp map[string]any
	_ = json.NewDecoder(rInv2.Body).Decode(&inv2Resp)
	_ = rInv2.Body.Close()
	inv2ID := int64(inv2Resp["invite"].(map[string]any)["id"].(float64))
	inv2Code := inv2Resp["code"].(string)

	rRev := doAuthedJSON(t, cl, ownerCookies, http.MethodDelete, fmt.Sprintf("%s/api/v1/users/invites/%d", ts.URL, inv2ID), "")
	_ = rRev.Body.Close()
	if rRev.StatusCode != http.StatusOK {
		t.Fatalf("revoke invite failed: %d", rRev.StatusCode)
	}
	rLookRev, _ := cl.Post(ts.URL+"/api/v1/auth/invite/lookup", "application/json",
		strings.NewReader(fmt.Sprintf(`{"code":%q}`, inv2Code)))
	_ = rLookRev.Body.Close()
	if rLookRev.StatusCode != http.StatusNotFound {
		t.Fatalf("revoked invite lookup should return 404, got %d", rLookRev.StatusCode)
	}
}
