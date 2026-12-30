package api_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

func TestLogin2FAPromptDoesNotCountAgainstLoginRateLimit(t *testing.T) {
	srv, _, _, ownerC, _, _, _ := setupMCPRBACServer(t)
	h := srv.Handler()
	jsonHdr := map[string]string{"Content-Type": "application/json"}
	const addr = "203.0.113.44:5000"

	// Enroll 2FA on owner account.
	rr := doAs(h, http.MethodPost, "/api/v1/auth/2fa/setup", `{"password":"ownerpass123"}`, addr, ownerC, jsonHdr)
	if rr.Code != http.StatusOK {
		t.Fatalf("2fa setup = %d: %s", rr.Code, rr.Body.String())
	}
	var setup struct {
		Secret string `json:"secret"`
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &setup)
	now := time.Now().UTC()
	setupCode := authenticatorCode(t, setup.Secret, now.Add(-30*time.Second))
	rr = doAs(h, http.MethodPost, "/api/v1/auth/2fa/verify", `{"code":"`+setupCode+`"}`, addr, ownerC, jsonHdr)
	if rr.Code != http.StatusOK {
		t.Fatalf("2fa verify = %d: %s", rr.Code, rr.Body.String())
	}

	// Step-1 password login with empty totp_code returns 401 totp_required and must NOT burn rate-limit quota.
	for i := 0; i < 12; i++ {
		rr = doAs(h, http.MethodPost, "/api/v1/auth/login", `{"username":"owner","password":"ownerpass123"}`, addr, nil, jsonHdr)
		if rr.Code == http.StatusTooManyRequests {
			t.Fatalf("attempt %d hit 429 on normal 2FA prompt after correct password: %s", i+1, rr.Body.String())
		}
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d = %d, want 401 totp_required: %s", i+1, rr.Code, rr.Body.String())
		}
	}

	// Completing login with the valid code must succeed (not 429).
	loginCode := authenticatorCode(t, setup.Secret, now)
	rr = doAs(h, http.MethodPost, "/api/v1/auth/login", `{"username":"owner","password":"ownerpass123","totp_code":"`+loginCode+`"}`, addr, nil, jsonHdr)
	if rr.Code != http.StatusOK {
		t.Fatalf("login with valid 2FA code = %d, want 200: %s", rr.Code, rr.Body.String())
	}

	// Wrong non-empty TOTP codes MUST still count against the login rate limiter and eventually return 429.
	hit429 := false
	for i := 0; i < 15; i++ {
		rr = doAs(h, http.MethodPost, "/api/v1/auth/login", `{"username":"owner","password":"ownerpass123","totp_code":"000000"}`, addr, nil, jsonHdr)
		if rr.Code == http.StatusTooManyRequests {
			hit429 = true
			break
		}
	}
	if !hit429 {
		t.Fatalf("expected repeated wrong TOTP codes to trigger 429 rate limit")
	}
}
