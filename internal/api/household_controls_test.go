package api_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
)

func TestHouseholdGuestExpiryDailyQuotaStreamCapAndAnnouncements(t *testing.T) {
	h := newExchangeHarness(t, "owneradmin", "OwnerPass123!")
	ctx := context.Background()

	// 1. Hosting mode + announcement + support link validation.
	resp, _ := h.doJSON(t, h.ownerCookie, http.MethodPatch, "/api/v1/settings", map[string]any{
		"support_link_url": "javascript:alert(1)",
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("javascript: support_link_url should fail 400, got %d", resp.StatusCode)
	}
	resp, _ = h.doJSON(t, h.ownerCookie, http.MethodPatch, "/api/v1/settings", map[string]any{
		"support_link_url": "http://example.com/donate",
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("http:// support_link_url should fail 400, got %d", resp.StatusCode)
	}

	resp, raw := h.doJSON(t, h.ownerCookie, http.MethodPatch, "/api/v1/settings", map[string]any{
		"hosting_mode":        "household",
		"server_announcement": "Welcome to Family Media!",
		"support_link_url":    "https://ko-fi.com/example",
		"support_link_label":  "Help with Server Costs",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("valid household settings failed: %d %s", resp.StatusCode, string(raw))
	}

	// 2. Owner accounts cannot be given an expiration date.
	resp, _ = h.doJSON(t, h.ownerCookie, http.MethodPatch, "/api/v1/users/1", map[string]any{
		"expires_at": "2030-01-01",
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("owner expires_at must be rejected 400, got %d", resp.StatusCode)
	}

	// 3. Create temporary guest with daily quota = 1, max_streams = 1, future expiry.
	tomorrow := time.Now().UTC().Add(48 * time.Hour).Format("2006-01-02")
	resp, raw = h.doJSON(t, h.ownerCookie, http.MethodPost, "/api/v1/users", map[string]any{
		"username":     "guest1",
		"password":     "GuestPassword123!",
		"role":         "member",
		"weekly_quota": 1,
		"quota_period": "daily",
		"max_streams":  1,
		"expires_at":   tomorrow,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create guest failed: %d %s", resp.StatusCode, string(raw))
	}
	var guest auth.HouseholdUser
	if err := json.Unmarshal(raw, &guest); err != nil {
		t.Fatalf("decode guest: %v", err)
	}
	if guest.QuotaPeriod != "daily" || guest.MaxStreams != 1 || guest.ExpiresAt == "" {
		t.Fatalf("unexpected guest fields: %+v", guest)
	}

	// Sign in as guest1.
	loginResp, loginRaw := h.doJSON(t, nil, http.MethodPost, "/api/v1/auth/login", map[string]any{
		"username": "guest1", "password": "GuestPassword123!",
	})
	if loginResp.StatusCode != http.StatusOK {
		t.Fatalf("guest login failed: %d %s", loginResp.StatusCode, string(loginRaw))
	}
	var guestCookie *http.Cookie
	for _, c := range loginResp.Cookies() {
		if c.Name == auth.SessionCookieName {
			guestCookie = c
		}
	}
	if guestCookie == nil {
		t.Fatalf("missing guest session cookie")
	}

	// Guest sees announcement AND support link in settings.
	resp, raw = h.doJSON(t, guestCookie, http.MethodGet, "/api/v1/settings", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("guest settings: %d", resp.StatusCode)
	}
	var gMap map[string]any
	_ = json.Unmarshal(raw, &gMap)
	if gMap["server_announcement"] != "Welcome to Family Media!" || gMap["support_link_url"] != "https://ko-fi.com/example" {
		t.Fatalf("member should see announcement and support link, got %+v", gMap)
	}

	// Child profile sees announcement but NOT support_link_url.
	resp, raw = h.doJSON(t, h.ownerCookie, http.MethodPost, "/api/v1/users", map[string]any{
		"username": "child1", "password": "ChildPassword123!", "role": "kid",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create child: %d %s", resp.StatusCode, string(raw))
	}
	cLogin, _ := h.doJSON(t, nil, http.MethodPost, "/api/v1/auth/login", map[string]any{
		"username": "child1", "password": "ChildPassword123!",
	})
	var childCookie *http.Cookie
	for _, c := range cLogin.Cookies() {
		if c.Name == auth.SessionCookieName {
			childCookie = c
		}
	}
	_, raw = h.doJSON(t, childCookie, http.MethodGet, "/api/v1/settings", nil)
	var cMap map[string]any
	_ = json.Unmarshal(raw, &cMap)
	if cMap["server_announcement"] != "Welcome to Family Media!" {
		t.Fatalf("child should see announcement")
	}
	if _, hasSup := cMap["support_link_url"]; hasSup {
		t.Fatalf("child profile must not see support_link_url")
	}

	// 4. Daily quota enforcement (1/day).
	resp, raw = h.doJSON(t, guestCookie, http.MethodPost, "/api/v1/requests", map[string]any{
		"media_type": "movie", "tmdb_id": 91001, "title": "Daily One", "year": 2024,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("first daily request failed: %d %s", resp.StatusCode, string(raw))
	}
	resp, raw = h.doJSON(t, guestCookie, http.MethodPost, "/api/v1/requests", map[string]any{
		"media_type": "movie", "tmdb_id": 91002, "title": "Daily Two", "year": 2024,
	})
	if resp.StatusCode != http.StatusTooManyRequests || !strings.Contains(string(raw), "daily") {
		t.Fatalf("second daily request should be 429 daily, got %d %s", resp.StatusCode, string(raw))
	}
	// Backdate first request by 25 hours -> daily quota resets!
	past25h := time.Now().UTC().Add(-25 * time.Hour).Format("2006-01-02T15:04:05.000000000Z")
	_ = h.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE requests SET created_at = ? WHERE user_id = ?", past25h, guest.ID)
		return err
	})
	resp, raw = h.doJSON(t, guestCookie, http.MethodPost, "/api/v1/requests", map[string]any{
		"media_type": "movie", "tmdb_id": 91002, "title": "Daily Two", "year": 2024,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("request after 25h should succeed under daily quota, got %d %s", resp.StatusCode, string(raw))
	}

	// 5. Pair a Watch API v1 device for guest, then expire guest -> both web session & Watch API v1 fail closed.
	resp, raw = h.doJSON(t, guestCookie, http.MethodPost, "/api/v1/connect/qr", map[string]any{
		"server_url": h.ts.URL,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("connect qr failed: %d %s", resp.StatusCode, string(raw))
	}
	var qrBody struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(raw, &qrBody)

	resp, raw = h.doJSON(t, nil, http.MethodPost, "/api/v1/connect/v1/redeem", map[string]any{
		"code": qrBody.Code, "device_name": "Guest iPhone", "platform": "ios",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("redeem failed: %d %s", resp.StatusCode, string(raw))
	}
	var redeemBody struct {
		DeviceToken string `json:"device_token"`
	}
	_ = json.Unmarshal(raw, &redeemBody)

	// Expire guest past the 3-day default grace window.
	expiredPastGrace := time.Now().UTC().Add(-96 * time.Hour).Format(time.RFC3339)
	resp, raw = h.doJSON(t, h.ownerCookie, http.MethodPatch, "/api/v1/users/"+strconv.FormatInt(guest.ID, 10), map[string]any{
		"expires_at": expiredPastGrace,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expire guest failed: %d %s", resp.StatusCode, string(raw))
	}

	// Existing web session must now fail 401.
	resp, _ = h.doJSON(t, guestCookie, http.MethodGet, "/api/v1/auth/me", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expired guest session should be 401, got %d", resp.StatusCode)
	}
	// Login must now fail 403 account_expired.
	resp, _ = h.doJSON(t, nil, http.MethodPost, "/api/v1/auth/login", map[string]any{
		"username": "guest1", "password": "GuestPassword123!",
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expired guest login should be 403, got %d", resp.StatusCode)
	}
	// Watch API v1 device token must also fail 401.
	wReq, _ := http.NewRequest(http.MethodGet, h.ts.URL+"/api/v1/watch/v1/catalog", nil)
	wReq.Header.Set("Authorization", "Bearer "+redeemBody.DeviceToken)
	wResp, err := http.DefaultClient.Do(wReq)
	if err != nil {
		t.Fatalf("watch v1 request: %v", err)
	}
	_ = wResp.Body.Close()
	if wResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expired guest watch device token should be 401, got %d", wResp.StatusCode)
	}

	// 6. Owner cleanup extras routes respond cleanly; child cannot call keep.
	if r, _ := h.doJSON(t, h.ownerCookie, http.MethodGet, "/api/v1/cleanup/trash", nil); r.StatusCode != http.StatusOK {
		t.Fatalf("GET trash expected 200, got %d", r.StatusCode)
	}
	if r, _ := h.doJSON(t, h.ownerCookie, http.MethodGet, "/api/v1/cleanup/storage-history", nil); r.StatusCode != http.StatusOK {
		t.Fatalf("GET storage-history expected 200, got %d", r.StatusCode)
	}
	if r, _ := h.doJSON(t, childCookie, http.MethodPost, "/api/v1/cleanup/leaving-soon/1/keep", map[string]any{}); r.StatusCode != http.StatusForbidden {
		t.Fatalf("child keep must be 403, got %d", r.StatusCode)
	}
}
