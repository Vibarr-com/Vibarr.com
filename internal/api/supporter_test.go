package api

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
)

type supporterTestEnv struct {
	t           *testing.T
	srv         *Server
	ts          *httptest.Server
	ownerID     int64
	ownerCookie *http.Cookie
	memberID    int64
	memCookie   *http.Cookie
	kidID       int64
	kidCookie   *http.Cookie
}

func newSupporterTestEnv(t *testing.T) *supporterTestEnv {
	t.Helper()
	srv := newInternalTestServer(t)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	env := &supporterTestEnv{
		t:   t,
		srv: srv,
		ts:  ts,
	}

	setupStatus, setupBody, setupCookies := env.doJSON(http.MethodPost, "/api/v1/auth/setup", map[string]any{
		"setup_token": "api-tests-setup-token",
		"username":    "owner",
		"password":    "OwnerPassword123!",
	}, nil)
	if setupStatus != http.StatusCreated {
		t.Fatalf("setup owner = %d %s", setupStatus, string(setupBody))
	}
	var ownerUser auth.User
	_ = json.Unmarshal(setupBody, &ownerUser)
	env.ownerID = ownerUser.ID
	env.ownerCookie = findCookieByName(setupCookies, auth.SessionCookieName)
	if env.ownerCookie == nil {
		t.Fatal("missing owner session cookie")
	}

	memStatus, memBody, _ := env.doJSON(http.MethodPost, "/api/v1/users", map[string]any{
		"username": "alice",
		"email":    "alice@example.com",
		"password": "AlicePassword123!",
		"role":     "member",
	}, []*http.Cookie{env.ownerCookie})
	if memStatus != http.StatusCreated {
		t.Fatalf("create member = %d %s", memStatus, string(memBody))
	}
	var memSummary auth.HouseholdUser
	_ = json.Unmarshal(memBody, &memSummary)
	env.memberID = memSummary.ID
	env.memCookie = env.login("alice", "AlicePassword123!")

	kidStatus, kidBody, _ := env.doJSON(http.MethodPost, "/api/v1/users", map[string]any{
		"username": "kiddo",
		"password": "KiddoPassword123!",
		"role":     "kid",
	}, []*http.Cookie{env.ownerCookie})
	if kidStatus != http.StatusCreated {
		t.Fatalf("create kid = %d %s", kidStatus, string(kidBody))
	}
	var kidSummary auth.HouseholdUser
	_ = json.Unmarshal(kidBody, &kidSummary)
	env.kidID = kidSummary.ID
	env.kidCookie = env.login("kiddo", "KiddoPassword123!")

	return env
}

func findCookieByName(cookies []*http.Cookie, name string) *http.Cookie {
	for _, c := range cookies {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func (e *supporterTestEnv) doRaw(method, path string, rawBody []byte, headers map[string]string, cookies []*http.Cookie) (int, []byte, []*http.Cookie) {
	e.t.Helper()
	var bodyReader io.Reader
	if rawBody != nil {
		bodyReader = bytes.NewReader(rawBody)
	}
	req, err := http.NewRequest(method, e.ts.URL+path, bodyReader)
	if err != nil {
		e.t.Fatalf("NewRequest: %v", err)
	}
	if rawBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	for _, c := range cookies {
		if c != nil {
			req.AddCookie(c)
		}
	}
	cl := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := cl.Do(req)
	if err != nil {
		e.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, data, resp.Cookies()
}

func (e *supporterTestEnv) doJSON(method, path string, payload any, cookies []*http.Cookie) (int, []byte, []*http.Cookie) {
	e.t.Helper()
	var raw []byte
	if payload != nil {
		var err error
		raw, err = json.Marshal(payload)
		if err != nil {
			e.t.Fatalf("json.Marshal: %v", err)
		}
	}
	return e.doRaw(method, path, raw, nil, cookies)
}

func (e *supporterTestEnv) login(username, password string) *http.Cookie {
	e.t.Helper()
	st, raw, cookies := e.doJSON(http.MethodPost, "/api/v1/auth/login", map[string]any{
		"username": username,
		"password": password,
	}, nil)
	if st != http.StatusOK {
		e.t.Fatalf("login %s = %d %s", username, st, string(raw))
	}
	c := findCookieByName(cookies, auth.SessionCookieName)
	if c == nil {
		e.t.Fatalf("login %s missing session cookie", username)
	}
	return c
}

func TestGraceEvaluateAccountExpiryAndLoginLifecycle(t *testing.T) {
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	exp := time.Date(2026, 6, 14, 12, 0, 0, 0, time.UTC).Format(time.RFC3339)

	// Owners and empty timestamps never expire.
	if hard, grace, end := auth.EvaluateAccountExpiry("owner", exp, 3, now); hard || grace || end != "" {
		t.Fatalf("owner should never expire, got hard=%v grace=%v end=%q", hard, grace, end)
	}
	if hard, grace, end := auth.EvaluateAccountExpiry("member", "", 3, now); hard || grace || end != "" {
		t.Fatalf("empty expires_at should never expire, got hard=%v grace=%v end=%q", hard, grace, end)
	}
	// Future timestamp is active.
	future := now.Add(24 * time.Hour).Format(time.RFC3339)
	if hard, grace, end := auth.EvaluateAccountExpiry("member", future, 3, now); hard || grace || end != "" {
		t.Fatalf("future expires_at should be active, got hard=%v grace=%v end=%q", hard, grace, end)
	}
	// Inside 3-day grace window (expired 24h ago).
	hard, grace, end := auth.EvaluateAccountExpiry("member", exp, 3, now)
	wantEnd := time.Date(2026, 6, 17, 12, 0, 0, 0, time.UTC).Format(time.RFC3339)
	if hard || !grace || end != wantEnd {
		t.Fatalf("expected in-grace until %s, got hard=%v grace=%v end=%q", wantEnd, hard, grace, end)
	}
	// Exact end of grace window is hard expired.
	endTime, _ := time.Parse(time.RFC3339, wantEnd)
	if hard, grace, end := auth.EvaluateAccountExpiry("member", exp, 3, endTime); !hard || grace || end != wantEnd {
		t.Fatalf("exact grace boundary should be hard-expired, got hard=%v grace=%v end=%q", hard, grace, end)
	}
	// Corrupt timestamp fails closed.
	if hard, grace, _ := auth.EvaluateAccountExpiry("member", "not-a-date", 3, now); !hard || grace {
		t.Fatalf("corrupt timestamp must fail closed, got hard=%v grace=%v", hard, grace)
	}

	env := newSupporterTestEnv(t)
	env.srv.auth.SetDefaultGraceDaysProvider(env.srv.DefaultSupporterGraceDays)

	// Configure supporter public info so hard-expired login returns it.
	st, body, _ := env.doJSON(http.MethodPut, "/api/v1/supporter/config", map[string]any{
		"enabled":            true,
		"headline":           "Keep the Server Running",
		"message":            "Contribute to extend your access.",
		"default_grace_days": 3,
		"paypal_me":          "familyhost",
		"tiers": []map[string]any{
			{"label": "1 Month", "days": 30, "amount": "$5"},
		},
	}, []*http.Cookie{env.ownerCookie})
	if st != http.StatusOK {
		t.Fatalf("PUT supporter/config = %d %s", st, string(body))
	}

	// Out-of-bounds grace_days rejected on PATCH /api/v1/users/{id}.
	for _, badGrace := range []int{-2, 91} {
		st, _, _ := env.doJSON(http.MethodPatch, fmt.Sprintf("/api/v1/users/%d", env.memberID), map[string]any{
			"grace_days": badGrace,
		}, []*http.Cookie{env.ownerCookie})
		if st != http.StatusBadRequest {
			t.Fatalf("grace_days=%d expected 400, got %d", badGrace, st)
		}
	}

	// Put Alice 24 hours past expires_at (inside 3-day grace window).
	past1d := time.Now().UTC().Add(-24 * time.Hour).Format(time.RFC3339)
	st, body, _ = env.doJSON(http.MethodPatch, fmt.Sprintf("/api/v1/users/%d", env.memberID), map[string]any{
		"expires_at": past1d,
		"grace_days": -1,
	}, []*http.Cookie{env.ownerCookie})
	if st != http.StatusOK {
		t.Fatalf("set in-grace expires_at = %d %s", st, string(body))
	}

	// Alice's existing session stays active and /api/v1/auth/me exposes in_grace + grace_ends_at.
	st, body, _ = env.doJSON(http.MethodGet, "/api/v1/auth/me", nil, []*http.Cookie{env.memCookie})
	if st != http.StatusOK {
		t.Fatalf("in-grace /auth/me = %d %s, want 200", st, string(body))
	}
	var meMap map[string]any
	_ = json.Unmarshal(body, &meMap)
	if meMap["in_grace"] != true {
		t.Fatalf("expected in_grace=true in /auth/me, got %v", meMap["in_grace"])
	}
	if ge, _ := meMap["grace_ends_at"].(string); ge == "" {
		t.Fatalf("expected non-empty grace_ends_at in /auth/me, got %v", meMap)
	}
	if _, hasPrefs := meMap["prefs"]; !hasPrefs {
		t.Fatalf("expected prefs in /auth/me, got %v", meMap)
	}

	// Alice can still sign in freshly while in grace, and request a renewal.
	env.memCookie = env.login("alice", "AlicePassword123!")
	st, body, _ = env.doJSON(http.MethodPost, "/api/v1/supporter/renewal-request", map[string]any{
		"note": "Sent via PayPal!\nThanks!",
	}, []*http.Cookie{env.memCookie})
	if st != http.StatusOK {
		t.Fatalf("POST renewal-request = %d %s", st, string(body))
	}

	// Now hard-expire Alice (5 days ago > 3-day grace).
	past5d := time.Now().UTC().Add(-5 * 24 * time.Hour).Format(time.RFC3339)
	st, body, _ = env.doJSON(http.MethodPatch, fmt.Sprintf("/api/v1/users/%d", env.memberID), map[string]any{
		"expires_at": past5d,
	}, []*http.Cookie{env.ownerCookie})
	if st != http.StatusOK {
		t.Fatalf("hard-expire user = %d %s", st, string(body))
	}

	// Existing session is now rejected.
	st, _, _ = env.doJSON(http.MethodGet, "/api/v1/auth/me", nil, []*http.Cookie{env.memCookie})
	if st != http.StatusUnauthorized {
		t.Fatalf("hard-expired session expected 401, got %d", st)
	}

	// Wrong password on hard-expired user MUST return 401 (never leak account_expired without valid password).
	st, body, _ = env.doJSON(http.MethodPost, "/api/v1/auth/login", map[string]any{
		"username": "alice",
		"password": "WrongPassword999!",
	}, nil)
	if st != http.StatusUnauthorized || strings.Contains(string(body), "account_expired") {
		t.Fatalf("wrong password on expired user must return 401 without enumeration, got %d %s", st, string(body))
	}

	// Valid password on hard-expired user returns 403 account_expired + supporter payload.
	st, body, _ = env.doJSON(http.MethodPost, "/api/v1/auth/login", map[string]any{
		"username": "alice",
		"password": "AlicePassword123!",
	}, nil)
	if st != http.StatusForbidden {
		t.Fatalf("hard-expired valid login expected 403, got %d %s", st, string(body))
	}
	var expResp map[string]any
	_ = json.Unmarshal(body, &expResp)
	if expResp["code"] != "account_expired" || expResp["error"] != "account expired" {
		t.Fatalf("unexpected 403 payload: %v", expResp)
	}
	supObj, _ := expResp["supporter"].(map[string]any)
	if supObj == nil || supObj["paypal_me"] != "https://paypal.me/familyhost" {
		t.Fatalf("expected normalized supporter info in 403 response, got %v", expResp["supporter"])
	}

	// Public renewal-notify requires valid password first and enforces 5/10m IP rate limit.
	st, _, _ = env.doJSON(http.MethodPost, "/api/v1/auth/renewal-notify", map[string]any{
		"username": "alice",
		"password": "BadPassword!",
		"note":     "fake",
	}, nil)
	if st != http.StatusUnauthorized {
		t.Fatalf("renewal-notify wrong password expected 401, got %d", st)
	}
	st, body, _ = env.doJSON(http.MethodPost, "/api/v1/auth/renewal-notify", map[string]any{
		"username": "alice",
		"password": "AlicePassword123!",
		"note":     "Just renewed for 30 days",
	}, nil)
	if st != http.StatusOK {
		t.Fatalf("renewal-notify valid password = %d %s", st, string(body))
	}
	// Exhaust remaining 3 slots (2 already used on this IP) -> 6th call must be 429.
	for i := 0; i < 3; i++ {
		_, _, _ = env.doJSON(http.MethodPost, "/api/v1/auth/renewal-notify", map[string]any{
			"username": "alice",
			"password": "AlicePassword123!",
		}, nil)
	}
	st, _, _ = env.doJSON(http.MethodPost, "/api/v1/auth/renewal-notify", map[string]any{
		"username": "alice",
		"password": "AlicePassword123!",
	}, nil)
	if st != http.StatusTooManyRequests {
		t.Fatalf("6th renewal-notify within 10m expected 429, got %d", st)
	}

	// Owner extends Alice by 30 days -> clears renewal_requested_at & renewal_note and restores login.
	st, body, _ = env.doJSON(http.MethodPost, fmt.Sprintf("/api/v1/users/%d/extend", env.memberID), map[string]any{
		"days": 30,
	}, []*http.Cookie{env.ownerCookie})
	if st != http.StatusOK {
		t.Fatalf("extend user = %d %s", st, string(body))
	}
	var extended auth.HouseholdUser
	_ = json.Unmarshal(body, &extended)
	if extended.Expired || extended.InGrace || extended.RenewalRequestedAt != "" || extended.RenewalNote != "" {
		t.Fatalf("extended user still flagged expired/renewal: %+v", extended)
	}
	env.memCookie = env.login("alice", "AlicePassword123!")
}

func TestSupporterConfigXSSWebhookAndPreferences(t *testing.T) {
	env := newSupporterTestEnv(t)

	// Anonymous rejected on both endpoints; member/kid rejected on /supporter/config.
	if st, _, _ := env.doJSON(http.MethodGet, "/api/v1/supporter/public", nil, nil); st != http.StatusUnauthorized {
		t.Fatalf("anon GET supporter/public = %d, want 401", st)
	}
	if st, _, _ := env.doJSON(http.MethodGet, "/api/v1/supporter/config", nil, []*http.Cookie{env.memCookie}); st != http.StatusForbidden {
		t.Fatalf("member GET supporter/config = %d, want 403", st)
	}
	if st, _, _ := env.doJSON(http.MethodPut, "/api/v1/supporter/config", map[string]any{"enabled": true}, []*http.Cookie{env.kidCookie}); st != http.StatusForbidden {
		t.Fatalf("kid PUT supporter/config = %d, want 403", st)
	}

	// Owner API key can read GET /supporter/config, but MUST be blocked from mutating PUT /supporter/config.
	_, ownerAPIKey, err := env.srv.auth.CreateAPIKey(context.Background(), env.ownerID, "admin-key", []string{"admin"})
	if err != nil {
		t.Fatalf("CreateAPIKey: %v", err)
	}
	st, _, _ := env.doRaw(http.MethodGet, "/api/v1/supporter/config", nil, map[string]string{"X-Api-Key": ownerAPIKey}, nil)
	if st != http.StatusOK {
		t.Fatalf("owner API key GET supporter/config = %d, want 200", st)
	}
	st, _, _ = env.doRaw(http.MethodPut, "/api/v1/supporter/config", []byte(`{"enabled":true}`), map[string]string{"X-Api-Key": ownerAPIKey, "Content-Type": "application/json"}, nil)
	if st != http.StatusForbidden {
		t.Fatalf("owner API key PUT supporter/config = %d, want 403 (interactive session required)", st)
	}

	// Every unsafe URL scheme (javascript:, data:, http:, embedded credentials, wrong paypal host) MUST fail 400.
	badPayloads := []map[string]any{
		{"stripe_link": "javascript:alert(document.cookie)"},
		{"kofi_url": "JAVASCRIPT:alert(1)"},
		{"cashapp_url": "data:text/html,<script>alert(1)</script>"},
		{"venmo_url": "http://venmo.com/insecure"},
		{"btcpay_url": "https://admin:secret@pay.example.com/invoice"},
		{"custom_url": "vbscript:msgbox(1)"},
		{"paypal_me": "https://evil.example.com/steal"},
		{"paypal_me": "javascript:alert(1)"},
		{"welcome_steps": []map[string]any{{"title": "Step 1", "body": "Hi", "link_url": "javascript:evil()"}}},
		{"crypto_wallets": []map[string]any{{"coin": "FAKECOIN", "address": "bc1qxy2kgdygjrsqtzq2n0yrf2493p83kkfjhx0wlh"}}},
		{"crypto_wallets": []map[string]any{{"coin": "BTC", "address": "javascript:alert(1)"}}},
	}
	for i, bad := range badPayloads {
		st, raw, _ := env.doJSON(http.MethodPut, "/api/v1/supporter/config", bad, []*http.Cookie{env.ownerCookie})
		if st != http.StatusBadRequest {
			t.Fatalf("unsafe payload #%d (%v) expected 400, got %d %s", i, bad, st, string(raw))
		}
	}

	// Save valid supporter config with rotated webhook secret, crypto wallet, and sleep_policy min_minutes=30.
	st, raw, _ := env.doJSON(http.MethodPut, "/api/v1/supporter/config", map[string]any{
		"enabled":               true,
		"headline":              "Household Hosting",
		"message":               "Optional contributions welcome.",
		"default_grace_days":    5,
		"paypal_me":             "@myhandle",
		"stripe_link":           "https://buy.stripe.com/test_123",
		"kofi_url":              "https://ko-fi.com/example",
		"webhook_enabled":       true,
		"rotate_webhook_secret": true,
		"crypto_wallets": []map[string]any{
			{"coin": "btc", "network": "Bitcoin", "address": "bc1qxy2kgdygjrsqtzq2n0yrf2493p83kkfjhx0wlh", "memo": "Main"},
		},
		"sleep_policy": map[string]any{
			"enabled":          true,
			"min_minutes":      30,
			"max_idle_minutes": 180,
		},
	}, []*http.Cookie{env.ownerCookie})
	if st != http.StatusOK {
		t.Fatalf("valid PUT supporter/config = %d %s", st, string(raw))
	}
	var putView map[string]any
	_ = json.Unmarshal(raw, &putView)
	webhookSecret, _ := putView["webhook_secret"].(string)
	if !strings.HasPrefix(webhookSecret, "whsec_") || putView["has_webhook_secret"] != true {
		t.Fatalf("expected one-time webhook_secret on rotation, got %v", putView)
	}
	if putView["paypal_me"] != "https://paypal.me/myhandle" {
		t.Fatalf("expected bare paypal handle normalization, got %v", putView["paypal_me"])
	}

	// Subsequent GET /supporter/config MUST NOT return raw webhook_secret, only has_webhook_secret: true.
	st, raw, _ = env.doJSON(http.MethodGet, "/api/v1/supporter/config", nil, []*http.Cookie{env.ownerCookie})
	if st != http.StatusOK {
		t.Fatalf("GET supporter/config = %d", st)
	}
	var getView map[string]any
	_ = json.Unmarshal(raw, &getView)
	if getView["has_webhook_secret"] != true {
		t.Fatalf("expected has_webhook_secret=true, got %v", getView)
	}
	if _, leaked := getView["webhook_secret"]; leaked {
		t.Fatalf("GET supporter/config leaked raw webhook_secret: %s", string(raw))
	}
	if strings.Contains(string(raw), webhookSecret) {
		t.Fatalf("GET supporter/config response contained raw secret")
	}

	// Member sees public links & welcome steps, never webhook fields; kid never sees payment links/wallets.
	st, raw, _ = env.doJSON(http.MethodGet, "/api/v1/supporter/public", nil, []*http.Cookie{env.memCookie})
	if st != http.StatusOK || strings.Contains(string(raw), "webhook") || !strings.Contains(string(raw), "https://paypal.me/myhandle") {
		t.Fatalf("unexpected member supporter/public: %d %s", st, string(raw))
	}
	st, raw, _ = env.doJSON(http.MethodGet, "/api/v1/supporter/public", nil, []*http.Cookie{env.kidCookie})
	if st != http.StatusOK || strings.Contains(string(raw), "paypal.me") || strings.Contains(string(raw), "bc1q") {
		t.Fatalf("kid supporter/public must strip payment links and crypto wallets: %s", string(raw))
	}

	// Inbound HMAC Renewal Webhook: signature, timestamp skew, owner protection, and replay protection.
	signWebhook := func(sec, ts string, body []byte) string {
		mac := hmac.New(sha256.New, []byte(sec))
		mac.Write([]byte(ts + "."))
		mac.Write(body)
		return "sha256=" + hex.EncodeToString(mac.Sum(nil))
	}
	whBody := []byte(`{"email":"alice@example.com","days":45}`)
	nowTS := strconv.FormatInt(time.Now().UTC().Unix(), 10)

	// Bad signature -> 401.
	st, _, _ = env.doRaw(http.MethodPost, "/api/v1/webhooks/inbound/renewal", whBody, map[string]string{
		"X-Vibarr-Timestamp": nowTS,
		"X-Vibarr-Signature": signWebhook("wrong_secret", nowTS, whBody),
	}, nil)
	if st != http.StatusUnauthorized {
		t.Fatalf("bad webhook signature expected 401, got %d", st)
	}

	// Stale timestamp (-600s) -> 401.
	oldTS := strconv.FormatInt(time.Now().UTC().Add(-10*time.Minute).Unix(), 10)
	st, _, _ = env.doRaw(http.MethodPost, "/api/v1/webhooks/inbound/renewal", whBody, map[string]string{
		"X-Vibarr-Timestamp": oldTS,
		"X-Vibarr-Signature": signWebhook(webhookSecret, oldTS, whBody),
	}, nil)
	if st != http.StatusUnauthorized {
		t.Fatalf("stale webhook timestamp expected 401, got %d", st)
	}

	// Owner target -> 400.
	ownerBody := []byte(`{"username":"owner","days":30}`)
	st, _, _ = env.doRaw(http.MethodPost, "/api/v1/webhooks/inbound/renewal", ownerBody, map[string]string{
		"X-Vibarr-Timestamp": nowTS,
		"X-Vibarr-Signature": signWebhook(webhookSecret, nowTS, ownerBody),
	}, nil)
	if st != http.StatusBadRequest {
		t.Fatalf("owner renewal webhook expected 400, got %d", st)
	}

	// Valid delivery -> 200 and extends Alice's expires_at.
	validSig := signWebhook(webhookSecret, nowTS, whBody)
	st, raw, _ = env.doRaw(http.MethodPost, "/api/v1/webhooks/inbound/renewal", whBody, map[string]string{
		"X-Vibarr-Timestamp": nowTS,
		"X-Vibarr-Signature": validSig,
	}, nil)
	if st != http.StatusOK {
		t.Fatalf("valid renewal webhook = %d %s", st, string(raw))
	}

	// Replaying the exact same valid signed webhook delivery within 300s -> 409 Conflict!
	st, _, _ = env.doRaw(http.MethodPost, "/api/v1/webhooks/inbound/renewal", whBody, map[string]string{
		"X-Vibarr-Timestamp": nowTS,
		"X-Vibarr-Signature": validSig,
	}, nil)
	if st != http.StatusConflict {
		t.Fatalf("replayed webhook delivery expected 409, got %d", st)
	}

	// Sleep timer policy enforcement on PATCH /api/v1/auth/preferences (min_minutes = 30).
	st, raw, _ = env.doJSON(http.MethodPatch, "/api/v1/auth/preferences", map[string]any{
		"sleep_minutes": 15,
	}, []*http.Cookie{env.memCookie})
	if st != http.StatusBadRequest {
		t.Fatalf("sleep_minutes=15 below admin min_minutes=30 expected 400, got %d %s", st, string(raw))
	}
	// Invalid subtitle preset -> 400.
	st, _, _ = env.doJSON(http.MethodPatch, "/api/v1/auth/preferences", map[string]any{
		"subtitle_preset": "neon_blink",
	}, []*http.Cookie{env.memCookie})
	if st != http.StatusBadRequest {
		t.Fatalf("invalid subtitle_preset expected 400, got %d", st)
	}
	// sleep_minutes = 0 (off) and sleep_minutes = 45 (>= 30) succeed.
	st, raw, _ = env.doJSON(http.MethodPatch, "/api/v1/auth/preferences", map[string]any{
		"sleep_minutes":      45,
		"stop_after_episode": true,
		"subtitle_preset":    "cinema_yellow",
		"hide_spoilers":      true,
	}, []*http.Cookie{env.memCookie})
	if st != http.StatusOK {
		t.Fatalf("valid PATCH preferences = %d %s", st, string(raw))
	}
	st, raw, _ = env.doJSON(http.MethodGet, "/api/v1/auth/preferences", nil, []*http.Cookie{env.memCookie})
	if st != http.StatusOK {
		t.Fatalf("GET preferences = %d", st)
	}
	var gotPrefs UserPlaybackPreferences
	_ = json.Unmarshal(raw, &gotPrefs)
	if gotPrefs.SleepMinutes != 45 || !gotPrefs.StopAfterEpisode || gotPrefs.SubtitlePreset != "cinema_yellow" || !gotPrefs.HideSpoilers {
		t.Fatalf("unexpected saved preferences: %+v", gotPrefs)
	}
	st, _, _ = env.doJSON(http.MethodPatch, "/api/v1/auth/preferences", map[string]any{
		"sleep_minutes": 0,
	}, []*http.Cookie{env.memCookie})
	if st != http.StatusOK {
		t.Fatalf("sleep_minutes=0 (off) must be allowed even when min_minutes>0, got %d", st)
	}
}

func TestCurfewOvernightBedtimeAndDailyScreenTimeLimit(t *testing.T) {
	env := newSupporterTestEnv(t)

	// Invalid curfew_json values must be rejected with 400.
	badCurfews := []string{
		"{not-json",
		`["array"]`,
		`{"enabled":true,"start_hhmm":"25:00","end_hhmm":"07:00"}`,
		`{"enabled":true,"tz":"Mars/Olympus_Mons"}`,
		`{"note":"` + strings.Repeat("x", 1030) + `"}`,
	}
	for _, bc := range badCurfews {
		st, _, _ := env.doJSON(http.MethodPatch, fmt.Sprintf("/api/v1/users/%d", env.kidID), map[string]any{
			"curfew_json": bc,
		}, []*http.Cookie{env.ownerCookie})
		if st != http.StatusBadRequest {
			t.Fatalf("bad curfew_json %q expected 400, got %d", bc[:min(30, len(bc))], st)
		}
	}

	// Configure overnight curfew 20:30 -> 07:00 in America/New_York + 60m daily limit for kid profile.
	curfewCfg := `{"enabled":true,"start_hhmm":"20:30","end_hhmm":"07:00","daily_limit_min":60,"tz":"America/New_York"}`
	st, raw, _ := env.doJSON(http.MethodPatch, fmt.Sprintf("/api/v1/users/%d", env.kidID), map[string]any{
		"curfew_json": curfewCfg,
	}, []*http.Cookie{env.ownerCookie})
	if st != http.StatusOK {
		t.Fatalf("save valid curfew_json = %d %s", st, string(raw))
	}

	nyLoc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatalf("LoadLocation: %v", err)
	}
	kidUser := &auth.User{ID: env.kidID, Username: "kiddo", Role: "kid"}
	ownerUser := &auth.User{ID: env.ownerID, Username: "owner", Role: "owner"}

	// Evening 21:15 NY -> blocked by overnight bedtime.
	t2115 := time.Date(2026, 5, 10, 21, 15, 0, 0, nyLoc)
	if blocked, status, code, _ := env.srv.CheckPlaybackPolicy(WithCurfewClock(context.Background(), t2115), kidUser); !blocked || status != http.StatusForbidden || code != "curfew_bedtime" {
		t.Fatalf("21:15 local expected curfew_bedtime 403, got blocked=%v status=%d code=%q", blocked, status, code)
	}
	// Early morning 02:30 NY -> still blocked by overnight bedtime.
	t0230 := time.Date(2026, 5, 11, 2, 30, 0, 0, nyLoc)
	if blocked, status, code, _ := env.srv.CheckPlaybackPolicy(WithCurfewClock(context.Background(), t0230), kidUser); !blocked || status != http.StatusForbidden || code != "curfew_bedtime" {
		t.Fatalf("02:30 local expected curfew_bedtime 403, got blocked=%v status=%d code=%q", blocked, status, code)
	}
	// Owner is never blocked at 02:30.
	if blocked, _, _, _ := env.srv.CheckPlaybackPolicy(WithCurfewClock(context.Background(), t0230), ownerUser); blocked {
		t.Fatal("owner must never be blocked by curfew")
	}
	// Exact wake-up 07:00 NY and afternoon 14:00 NY -> allowed while under daily limit.
	t0700 := time.Date(2026, 5, 11, 7, 0, 0, 0, nyLoc)
	if blocked, _, code, _ := env.srv.CheckPlaybackPolicy(WithCurfewClock(context.Background(), t0700), kidUser); blocked {
		t.Fatalf("07:00 local expected allowed, got blocked code=%q", code)
	}
	t1400 := time.Date(2026, 5, 11, 14, 0, 0, 0, nyLoc)
	if blocked, _, code, _ := env.srv.CheckPlaybackPolicy(WithCurfewClock(context.Background(), t1400), kidUser); blocked {
		t.Fatalf("14:00 local expected allowed, got blocked code=%q", code)
	}

	// Seed watch_history: 5000s yesterday (ignored) + 2400s today (40m < 60m -> allowed), then +1500s today (65m >= 60m -> blocked).
	yesterdayTS := time.Date(2026, 5, 10, 15, 0, 0, 0, nyLoc).UTC().Format(time.RFC3339)
	todayTS1 := time.Date(2026, 5, 11, 10, 0, 0, 0, nyLoc).UTC().Format(time.RFC3339)
	todayTS2 := time.Date(2026, 5, 11, 12, 30, 0, 0, nyLoc).UTC().Format(time.RFC3339)

	err = env.srv.db.WriteMain(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`
			INSERT INTO watch_history (session_key, user_id, username, media_type, title, started_at, updated_at, watched_sec, duration_s, completed)
			VALUES
				('kid-yest', ?, 'kiddo', 'movie', 'Cartoon 1', ?, ?, 5000, 5400, 1),
				('kid-tod1', ?, 'kiddo', 'movie', 'Cartoon 2', ?, ?, 2400, 3600, 0)
		`, env.kidID, yesterdayTS, yesterdayTS, env.kidID, todayTS1, todayTS1)
		return err
	})
	if err != nil {
		t.Fatalf("seed watch_history: %v", err)
	}
	if blocked, _, code, _ := env.srv.CheckPlaybackPolicy(WithCurfewClock(context.Background(), t1400), kidUser); blocked {
		t.Fatalf("40m watched today (< 60m limit) should be allowed, got code=%q", code)
	}

	err = env.srv.db.WriteMain(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`
			INSERT INTO watch_history (session_key, user_id, username, media_type, title, started_at, updated_at, watched_sec, duration_s, completed)
			VALUES ('kid-tod2', ?, 'kiddo', 'movie', 'Cartoon 3', ?, ?, 1500, 3600, 0)
		`, env.kidID, todayTS2, todayTS2)
		return err
	})
	if err != nil {
		t.Fatalf("seed watch_history 2: %v", err)
	}
	if blocked, status, code, _ := env.srv.CheckPlaybackPolicy(WithCurfewClock(context.Background(), t1400), kidUser); !blocked || status != http.StatusForbidden || code != "curfew_daily_limit" {
		t.Fatalf("65m watched today (>= 60m limit) expected 403 curfew_daily_limit, got blocked=%v status=%d code=%q", blocked, status, code)
	}
}

func TestHouseholdEnrollmentIsolationPINAndBruteForceLockout(t *testing.T) {
	env := newSupporterTestEnv(t)

	// 1. Anonymous visitor without vibarr_household cookie NEVER enumerates profiles and cannot switch.
	st, raw, _ := env.doJSON(http.MethodGet, "/api/v1/auth/household/profiles", nil, nil)
	if st != http.StatusOK {
		t.Fatalf("anon household/profiles = %d", st)
	}
	var anonResp struct {
		Enrolled bool               `json:"enrolled"`
		Profiles []HouseholdProfile `json:"profiles"`
	}
	_ = json.Unmarshal(raw, &anonResp)
	if anonResp.Enrolled || len(anonResp.Profiles) != 0 || strings.Contains(string(raw), "alice") || strings.Contains(string(raw), "owner") {
		t.Fatalf("unenrolled household/profiles leaked usernames: %s", string(raw))
	}
	st, _, _ = env.doJSON(http.MethodPost, "/api/v1/auth/household/switch", map[string]any{"user_id": env.kidID}, nil)
	if st != http.StatusForbidden {
		t.Fatalf("unenrolled household/switch expected 403, got %d", st)
	}

	// Forged cookie must also fail closed.
	forged := &http.Cookie{Name: HouseholdEnrollCookieName, Value: "eyJ2IjoxLCJleHAiOjk5OTk5OTk5OTl9.forgedsignature"}
	st, raw, _ = env.doJSON(http.MethodGet, "/api/v1/auth/household/profiles", nil, []*http.Cookie{forged})
	_ = json.Unmarshal(raw, &anonResp)
	if st != http.StatusOK || anonResp.Enrolled || len(anonResp.Profiles) != 0 {
		t.Fatalf("forged household cookie should return enrolled=false, got %s", string(raw))
	}

	// 2. Member cannot enroll household browser; interactive owner CAN enroll.
	if st, _, _ := env.doJSON(http.MethodPost, "/api/v1/auth/household/enroll", map[string]any{}, []*http.Cookie{env.memCookie}); st != http.StatusForbidden {
		t.Fatalf("member enroll expected 403, got %d", st)
	}
	st, raw, enrollCookies := env.doJSON(http.MethodPost, "/api/v1/auth/household/enroll", map[string]any{}, []*http.Cookie{env.ownerCookie})
	if st != http.StatusOK {
		t.Fatalf("owner enroll = %d %s", st, string(raw))
	}
	hhCookie := findCookieByName(enrollCookies, HouseholdEnrollCookieName)
	if hhCookie == nil || !hhCookie.HttpOnly || hhCookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("expected HttpOnly SameSite=Lax vibarr_household cookie, got %+v", hhCookie)
	}

	// Enrolled browser lists active profiles.
	st, raw, _ = env.doJSON(http.MethodGet, "/api/v1/auth/household/profiles", nil, []*http.Cookie{hhCookie})
	if st != http.StatusOK {
		t.Fatalf("enrolled household/profiles = %d", st)
	}
	var enrolledResp struct {
		Enrolled bool               `json:"enrolled"`
		Profiles []HouseholdProfile `json:"profiles"`
	}
	_ = json.Unmarshal(raw, &enrolledResp)
	if !enrolledResp.Enrolled || len(enrolledResp.Profiles) != 3 {
		t.Fatalf("expected 3 active household profiles, got %+v", enrolledResp)
	}

	// 3. Owner AND un-PINned adult member (when a kid account exists) must NEVER allow PIN-less jump via household/switch.
	st, _, _ = env.doJSON(http.MethodPost, "/api/v1/auth/household/switch", map[string]any{
		"user_id": env.ownerID,
	}, []*http.Cookie{hhCookie})
	if st != http.StatusForbidden {
		t.Fatalf("PIN-less jump into owner account expected 403, got %d", st)
	}
	st, _, _ = env.doJSON(http.MethodPost, "/api/v1/auth/household/switch", map[string]any{
		"user_id": env.memberID,
	}, []*http.Cookie{hhCookie})
	if st != http.StatusForbidden {
		t.Fatalf("PIN-less jump into adult member account when kid exists expected 403, got %d", st)
	}

	// Kid profile (no PIN, no 2FA) CAN switch on enrolled browser.
	st, _, swCookies := env.doJSON(http.MethodPost, "/api/v1/auth/household/switch", map[string]any{
		"user_id": env.kidID,
	}, []*http.Cookie{hhCookie})
	if st != http.StatusOK || findCookieByName(swCookies, auth.SessionCookieName) == nil {
		t.Fatalf("PIN-less kid switch on enrolled browser failed: %d", st)
	}

	// 4. Setting PIN on owner requires current password; bad PIN formats rejected.
	if st, _, _ := env.doJSON(http.MethodPut, "/api/v1/auth/pin", map[string]any{"pin": "12ab", "password": "OwnerPassword123!"}, []*http.Cookie{env.ownerCookie}); st != http.StatusBadRequest {
		t.Fatalf("non-numeric PIN expected 400, got %d", st)
	}
	if st, _, _ := env.doJSON(http.MethodPut, "/api/v1/auth/pin", map[string]any{"pin": "123", "password": "OwnerPassword123!"}, []*http.Cookie{env.ownerCookie}); st != http.StatusBadRequest {
		t.Fatalf("3-digit PIN expected 400, got %d", st)
	}
	if st, _, _ := env.doJSON(http.MethodPut, "/api/v1/auth/pin", map[string]any{"pin": "4826"}, []*http.Cookie{env.ownerCookie}); st != http.StatusForbidden {
		t.Fatalf("owner setting PIN without current password expected 403, got %d", st)
	}
	if st, _, _ := env.doJSON(http.MethodPut, "/api/v1/auth/pin", map[string]any{"pin": "4826", "password": "OwnerPassword123!"}, []*http.Cookie{env.ownerCookie}); st != http.StatusOK {
		t.Fatalf("owner setting PIN with valid password failed: %d", st)
	}

	// Owner switch now succeeds with valid PIN 4826.
	st, _, swCookies = env.doJSON(http.MethodPost, "/api/v1/auth/household/switch", map[string]any{
		"user_id": env.ownerID,
		"pin":     "4826",
	}, []*http.Cookie{hhCookie})
	if st != http.StatusOK || findCookieByName(swCookies, auth.SessionCookieName) == nil {
		t.Fatalf("owner switch with valid PIN expected 200, got %d", st)
	}

	// 5. Brute-force protection: 5 wrong PIN tries -> 15m lockout (429 on 6th attempt even with right PIN).
	for i := 0; i < 5; i++ {
		st, _, _ := env.doJSON(http.MethodPost, "/api/v1/auth/household/switch", map[string]any{
			"user_id": env.ownerID,
			"pin":     "0000",
		}, []*http.Cookie{hhCookie})
		if st != http.StatusUnauthorized {
			t.Fatalf("wrong PIN attempt %d expected 401, got %d", i+1, st)
		}
	}
	st, _, _ = env.doJSON(http.MethodPost, "/api/v1/auth/household/switch", map[string]any{
		"user_id": env.ownerID,
		"pin":     "4826",
	}, []*http.Cookie{hhCookie})
	if st != http.StatusTooManyRequests {
		t.Fatalf("6th PIN attempt after 5 failures expected 429 lockout, got %d", st)
	}

	// 6. Unenroll clears household cookie AND invalidates old cookie server-side by rotating secret.
	st, _, unCookies := env.doJSON(http.MethodDelete, "/api/v1/auth/household/enroll", nil, []*http.Cookie{env.ownerCookie, hhCookie})
	if st != http.StatusOK {
		t.Fatalf("DELETE household/enroll = %d", st)
	}
	cleared := findCookieByName(unCookies, HouseholdEnrollCookieName)
	if cleared == nil || cleared.MaxAge >= 0 {
		t.Fatalf("expected cleared vibarr_household cookie, got %+v", cleared)
	}
	st, raw, _ = env.doJSON(http.MethodGet, "/api/v1/auth/household/profiles", nil, []*http.Cookie{hhCookie})
	_ = json.Unmarshal(raw, &anonResp)
	if st != http.StatusOK || anonResp.Enrolled || len(anonResp.Profiles) != 0 {
		t.Fatalf("old household cookie must be invalidated server-side after unenroll: %s", string(raw))
	}
}

func TestLockdownModeAndAnnouncementBanner(t *testing.T) {
	env := newSupporterTestEnv(t)

	// 1. Server Announcement Banner + safe_to_restart / active_streams visibility.
	if st, _, _ := env.doJSON(http.MethodPut, "/api/v1/system/announcement", map[string]any{
		"enabled": true, "level": "info", "message": "hi",
	}, []*http.Cookie{env.memCookie}); st != http.StatusForbidden {
		t.Fatalf("member PUT announcement expected 403, got %d", st)
	}

	st, raw, _ := env.doJSON(http.MethodPut, "/api/v1/system/announcement", map[string]any{
		"enabled": true,
		"level":   "maintenance",
		"message": "Restarting tonight at 11 PM for disk upgrade.",
	}, []*http.Cookie{env.ownerCookie})
	if st != http.StatusOK {
		t.Fatalf("owner PUT announcement = %d %s", st, string(raw))
	}
	var ownerAnn map[string]any
	_ = json.Unmarshal(raw, &ownerAnn)
	if ownerAnn["enabled"] != true || ownerAnn["level"] != "maintenance" || ownerAnn["safe_to_restart"] != true {
		t.Fatalf("expected owner announcement with safe_to_restart=true, got %v", ownerAnn)
	}
	if _, hasStreams := ownerAnn["active_streams"]; !hasStreams {
		t.Fatalf("expected active_streams for owner, got %v", ownerAnn)
	}

	// Simulate an active stream -> owner sees safe_to_restart=false, active_streams=1.
	env.srv.playerStreamsMu.Lock()
	env.srv.playerStreams[env.memberID] = 1
	env.srv.playerStreamsMu.Unlock()
	st, raw, _ = env.doJSON(http.MethodGet, "/api/v1/system/announcement", nil, []*http.Cookie{env.ownerCookie})
	_ = json.Unmarshal(raw, &ownerAnn)
	env.srv.playerStreamsMu.Lock()
	delete(env.srv.playerStreams, env.memberID)
	env.srv.playerStreamsMu.Unlock()
	if st != http.StatusOK || ownerAnn["safe_to_restart"] != false || int(ownerAnn["active_streams"].(float64)) != 1 {
		t.Fatalf("expected safe_to_restart=false with 1 active stream, got %v", ownerAnn)
	}

	// Member sees banner message, NOT owner restart diagnostics.
	st, raw, _ = env.doJSON(http.MethodGet, "/api/v1/system/announcement", nil, []*http.Cookie{env.memCookie})
	var memAnn map[string]any
	_ = json.Unmarshal(raw, &memAnn)
	if st != http.StatusOK || memAnn["message"] != "Restarting tonight at 11 PM for disk upgrade." {
		t.Fatalf("member GET announcement = %d %s", st, string(raw))
	}
	if _, leaked := memAnn["safe_to_restart"]; leaked {
		t.Fatalf("non-owner must not see safe_to_restart: %v", memAnn)
	}
	if memAnn["dismissible"] != true {
		t.Fatalf("expected default dismissible=true, got %v", memAnn["dismissible"])
	}

	// 2. Prepare an invite, an enrolled household cookie, and an enabled renewal webhook before Lockdown.
	st, invRaw, _ := env.doJSON(http.MethodPost, "/api/v1/users/invites", map[string]any{
		"label": "Friend", "role": "member", "max_uses": 1, "expires_hours": 24,
	}, []*http.Cookie{env.ownerCookie})
	if st != http.StatusCreated {
		t.Fatalf("create invite = %d %s", st, string(invRaw))
	}
	var invRes struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(invRaw, &invRes)

	_, _, enrollCookies := env.doJSON(http.MethodPost, "/api/v1/auth/household/enroll", map[string]any{}, []*http.Cookie{env.ownerCookie})
	hhCookie := findCookieByName(enrollCookies, HouseholdEnrollCookieName)
	_, _, _ = env.doJSON(http.MethodPut, "/api/v1/auth/pin", map[string]any{"pin": "9182", "password": "OwnerPassword123!"}, []*http.Cookie{env.ownerCookie})

	_, supRaw, _ := env.doJSON(http.MethodPut, "/api/v1/supporter/config", map[string]any{
		"enabled": true, "webhook_enabled": true, "rotate_webhook_secret": true,
	}, []*http.Cookie{env.ownerCookie})
	var supResp map[string]any
	_ = json.Unmarshal(supRaw, &supResp)
	whSecret, _ := supResp["webhook_secret"].(string)

	// 3. Enable 1-Click Panic Lockdown with kick_sessions: true!
	if st, _, _ := env.doJSON(http.MethodPost, "/api/v1/security/lockdown", map[string]any{"enabled": true}, []*http.Cookie{env.memCookie}); st != http.StatusForbidden {
		t.Fatalf("member POST lockdown expected 403, got %d", st)
	}
	st, raw, _ = env.doJSON(http.MethodPost, "/api/v1/security/lockdown", map[string]any{
		"enabled":       true,
		"reason":        "Maintenance window",
		"kick_sessions": true,
	}, []*http.Cookie{env.ownerCookie})
	if st != http.StatusOK {
		t.Fatalf("owner enable lockdown = %d %s", st, string(raw))
	}

	// Member and kid sessions were immediately kicked (401), while owner session remains valid (200).
	if st, _, _ := env.doJSON(http.MethodGet, "/api/v1/auth/me", nil, []*http.Cookie{env.memCookie}); st != http.StatusUnauthorized {
		t.Fatalf("kicked member session expected 401, got %d", st)
	}
	if st, _, _ := env.doJSON(http.MethodGet, "/api/v1/auth/me", nil, []*http.Cookie{env.kidCookie}); st != http.StatusUnauthorized {
		t.Fatalf("kicked kid session expected 401, got %d", st)
	}
	if st, _, _ := env.doJSON(http.MethodGet, "/api/v1/auth/me", nil, []*http.Cookie{env.ownerCookie}); st != http.StatusOK {
		t.Fatalf("owner session must survive lockdown, got %d", st)
	}

	// Non-owner login blocked with 423 Locked; wrong password still 401; owner login still 200.
	st, _, _ = env.doJSON(http.MethodPost, "/api/v1/auth/login", map[string]any{
		"username": "alice", "password": "WrongPassword!",
	}, nil)
	if st != http.StatusUnauthorized {
		t.Fatalf("wrong password during lockdown must still return 401, got %d", st)
	}
	st, raw, _ = env.doJSON(http.MethodPost, "/api/v1/auth/login", map[string]any{
		"username": "alice", "password": "AlicePassword123!",
	}, nil)
	if st != http.StatusLocked || !strings.Contains(string(raw), "Server is temporarily in maintenance lockdown") {
		t.Fatalf("member login during lockdown expected 423, got %d %s", st, string(raw))
	}
	_ = env.login("owner", "OwnerPassword123!")

	// Invite acceptance blocked with 423 Locked (invite is not burned).
	st, _, _ = env.doJSON(http.MethodPost, "/api/v1/auth/invite/accept", map[string]any{
		"code": invRes.Code, "username": "newfriend", "password": "FriendPassword123!",
	}, nil)
	if st != http.StatusLocked {
		t.Fatalf("accept invite during lockdown expected 423, got %d", st)
	}

	// Inbound renewal webhook blocked with 423 Locked.
	whPayload := []byte(`{"username":"alice","days":30}`)
	tsStr := strconv.FormatInt(time.Now().UTC().Unix(), 10)
	mac := hmac.New(sha256.New, []byte(whSecret))
	mac.Write([]byte(tsStr + "."))
	mac.Write(whPayload)
	st, _, _ = env.doRaw(http.MethodPost, "/api/v1/webhooks/inbound/renewal", whPayload, map[string]string{
		"X-Vibarr-Timestamp": tsStr,
		"X-Vibarr-Signature": "sha256=" + hex.EncodeToString(mac.Sum(nil)),
	}, nil)
	if st != http.StatusLocked {
		t.Fatalf("inbound webhook during lockdown expected 423, got %d", st)
	}

	// Household switch to kid/member blocked with 423 Locked; switch to owner with valid PIN allowed.
	st, _, _ = env.doJSON(http.MethodPost, "/api/v1/auth/household/switch", map[string]any{
		"user_id": env.kidID,
	}, []*http.Cookie{hhCookie})
	if st != http.StatusLocked {
		t.Fatalf("household switch to kid during lockdown expected 423, got %d", st)
	}
	st, _, _ = env.doJSON(http.MethodPost, "/api/v1/auth/household/switch", map[string]any{
		"user_id": env.ownerID, "pin": "9182",
	}, []*http.Cookie{hhCookie})
	if st != http.StatusOK {
		t.Fatalf("household switch to owner with PIN during lockdown expected 200, got %d", st)
	}

	// CheckPlaybackPolicy blocks non-owners with 423 and allows owner.
	if blocked, status, _, _ := env.srv.CheckPlaybackPolicy(context.Background(), &auth.User{ID: env.memberID, Role: "member"}); !blocked || status != http.StatusLocked {
		t.Fatalf("CheckPlaybackPolicy member during lockdown expected 423, got blocked=%v status=%d", blocked, status)
	}
	if blocked, _, _, _ := env.srv.CheckPlaybackPolicy(context.Background(), &auth.User{ID: env.ownerID, Role: "owner"}); blocked {
		t.Fatal("CheckPlaybackPolicy must not block owner during lockdown")
	}

	// 4. Disable lockdown -> member login and invite acceptance work again.
	st, _, _ = env.doJSON(http.MethodPost, "/api/v1/security/lockdown", map[string]any{
		"enabled": false,
	}, []*http.Cookie{env.ownerCookie})
	if st != http.StatusOK {
		t.Fatalf("disable lockdown = %d", st)
	}
	env.memCookie = env.login("alice", "AlicePassword123!")
	st, _, _ = env.doJSON(http.MethodPost, "/api/v1/auth/invite/accept", map[string]any{
		"code": invRes.Code, "username": "newfriend", "password": "FriendPassword123!",
	}, nil)
	if st != http.StatusCreated {
		t.Fatalf("accept invite after lifting lockdown expected 201, got %d", st)
	}
}

func TestHouseholdPINOwnerSessionCannotPerformAdminSecurityMutations(t *testing.T) {
	env := newSupporterTestEnv(t)
	st, _, cookies := env.doJSON(http.MethodPost, "/api/v1/auth/household/enroll", nil, []*http.Cookie{env.ownerCookie})
	if st != http.StatusOK {
		t.Fatalf("enroll = %d", st)
	}
	hhCookie := findCookieByName(cookies, HouseholdEnrollCookieName)
	if hhCookie == nil {
		t.Fatal("missing household cookie")
	}
	if st, _, _ := env.doJSON(http.MethodPut, "/api/v1/auth/pin", map[string]any{"pin": "7391", "password": "OwnerPassword123!"}, []*http.Cookie{env.ownerCookie}); st != http.StatusOK {
		t.Fatalf("set owner PIN = %d", st)
	}
	st, _, swCookies := env.doJSON(http.MethodPost, "/api/v1/auth/household/switch", map[string]any{
		"user_id": env.ownerID, "pin": "7391",
	}, []*http.Cookie{hhCookie})
	if st != http.StatusOK {
		t.Fatalf("owner PIN switch = %d", st)
	}
	pinSessCookie := findCookieByName(swCookies, auth.SessionCookieName)
	if pinSessCookie == nil {
		t.Fatal("missing session cookie from PIN switch")
	}
	// PIN-switched owner session must NOT be allowed to mint API keys, toggle lockdown, or create/demote owners.
	if st, _, _ := env.doJSON(http.MethodPost, "/api/v1/auth/api-keys", map[string]any{"name": "escalated", "scopes": []string{"admin"}}, []*http.Cookie{pinSessCookie}); st != http.StatusForbidden {
		t.Fatalf("PIN-switched owner minting API key = %d, want 403", st)
	}
	if st, _, _ := env.doJSON(http.MethodPost, "/api/v1/security/lockdown", map[string]any{"enabled": true}, []*http.Cookie{pinSessCookie}); st != http.StatusForbidden {
		t.Fatalf("PIN-switched owner toggling lockdown = %d, want 403", st)
	}
	if st, _, _ := env.doJSON(http.MethodPost, "/api/v1/users", map[string]any{"username": "rogue", "password": "RoguePassword123!", "role": "owner"}, []*http.Cookie{pinSessCookie}); st != http.StatusForbidden {
		t.Fatalf("PIN-switched owner creating owner = %d, want 403", st)
	}
}

func TestSystemAnnouncementDismissible(t *testing.T) {
	env := newSupporterTestEnv(t)

	// 1. Default when omitted is dismissible=true.
	st, raw, _ := env.doJSON(http.MethodPut, "/api/v1/system/announcement", map[string]any{
		"enabled": true,
		"level":   "info",
		"message": "Default dismissible banner",
	}, []*http.Cookie{env.ownerCookie})
	if st != http.StatusOK {
		t.Fatalf("PUT default dismissible = %d %s", st, string(raw))
	}
	var payload map[string]any
	_ = json.Unmarshal(raw, &payload)
	if payload["dismissible"] != true {
		t.Fatalf("default dismissible = %v, want true", payload["dismissible"])
	}

	// 2. Setting dismissible=false persists and is visible to both owner and member.
	st, raw, _ = env.doJSON(http.MethodPut, "/api/v1/system/announcement", map[string]any{
		"enabled":     true,
		"level":       "maintenance",
		"message":     "Non-dismissible outage notice",
		"dismissible": false,
	}, []*http.Cookie{env.ownerCookie})
	if st != http.StatusOK {
		t.Fatalf("PUT dismissible=false = %d %s", st, string(raw))
	}
	payload = nil
	_ = json.Unmarshal(raw, &payload)
	if payload["dismissible"] != false {
		t.Fatalf("PUT response dismissible = %v, want false", payload["dismissible"])
	}

	st, raw, _ = env.doJSON(http.MethodGet, "/api/v1/system/announcement", nil, []*http.Cookie{env.memCookie})
	if st != http.StatusOK {
		t.Fatalf("member GET announcement = %d %s", st, string(raw))
	}
	payload = nil
	_ = json.Unmarshal(raw, &payload)
	if payload["dismissible"] != false {
		t.Fatalf("member GET dismissible = %v, want false", payload["dismissible"])
	}
}
