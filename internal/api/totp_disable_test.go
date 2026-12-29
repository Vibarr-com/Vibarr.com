package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestDisable2FARequiresPasswordSessionAndBothFactors(t *testing.T) {
	srv, _, _, ownerCookie, memberCookie, _, _ := setupMCPRBACServer(t)
	h := srv.Handler()

	doReq := func(ck *http.Cookie, apiKey, method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if ck != nil {
			req.AddCookie(ck)
		}
		if apiKey != "" {
			req.Header.Set("X-Api-Key", apiKey)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// Mint an owner API key to verify API-key auth cannot disable 2FA.
	keyRec := doReq(ownerCookie, "", http.MethodPost, "/api/v1/auth/api-keys", `{"name":"test-key","scopes":["admin"]}`)
	if keyRec.Code != http.StatusCreated {
		t.Fatalf("create api key: %d %s", keyRec.Code, keyRec.Body.String())
	}
	var keyOut struct {
		APIKey string `json:"api_key"`
	}
	if err := json.Unmarshal(keyRec.Body.Bytes(), &keyOut); err != nil || keyOut.APIKey == "" {
		t.Fatalf("decode api key: %v %s", err, keyRec.Body.String())
	}

	// Anonymous -> 401.
	if rec := doReq(nil, "", http.MethodPost, "/api/v1/auth/2fa/disable", `{"password":"ownerpass123","current_code":"000000"}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anon POST /2fa/disable = %d, want 401", rec.Code)
	}

	// API key -> 403.
	if rec := doReq(nil, keyOut.APIKey, http.MethodPost, "/api/v1/auth/2fa/disable", `{"password":"ownerpass123","current_code":"000000"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("api key POST /2fa/disable = %d %s, want 403", rec.Code, rec.Body.String())
	}

	// Owner without 2FA enabled -> 400.
	if rec := doReq(ownerCookie, "", http.MethodPost, "/api/v1/auth/2fa/disable", `{"password":"ownerpass123","current_code":"000000"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("disable when 2FA off = %d %s, want 400", rec.Code, rec.Body.String())
	}

	// Enroll 2FA on owner account.
	setupRec := doReq(ownerCookie, "", http.MethodPost, "/api/v1/auth/2fa/setup", `{"password":"ownerpass123"}`)
	if setupRec.Code != http.StatusOK {
		t.Fatalf("setup 2FA failed: %d %s", setupRec.Code, setupRec.Body.String())
	}
	var setupData struct {
		Secret string `json:"secret"`
	}
	if err := json.Unmarshal(setupRec.Body.Bytes(), &setupData); err != nil || setupData.Secret == "" {
		t.Fatalf("decode 2FA secret: %v %s", err, setupRec.Body.String())
	}

	// Verify with step t0 - 30s so current step t0 stays fresh for disable confirmation.
	now := time.Now().UTC()
	pastCode := authenticatorCode(t, setupData.Secret, now.Add(-30*time.Second))
	if rec := doReq(ownerCookie, "", http.MethodPost, "/api/v1/auth/2fa/verify", `{"code":"`+pastCode+`"}`); rec.Code != http.StatusOK {
		t.Fatalf("verify 2FA failed: %d %s", rec.Code, rec.Body.String())
	}

	// Missing code (password only) -> 403.
	if rec := doReq(ownerCookie, "", http.MethodPost, "/api/v1/auth/2fa/disable", `{"password":"ownerpass123"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("disable with password only = %d %s, want 403", rec.Code, rec.Body.String())
	}

	// Missing password (code only) -> 403.
	nowCode := authenticatorCode(t, setupData.Secret, now)
	if rec := doReq(ownerCookie, "", http.MethodPost, "/api/v1/auth/2fa/disable", `{"current_code":"`+nowCode+`"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("disable with code only = %d %s, want 403", rec.Code, rec.Body.String())
	}

	// Wrong password + valid code -> 403 (must NOT burn the TOTP step before password passes).
	if rec := doReq(ownerCookie, "", http.MethodPost, "/api/v1/auth/2fa/disable", `{"password":"WrongPassword!99","current_code":"`+nowCode+`"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("disable with wrong password = %d %s, want 403", rec.Code, rec.Body.String())
	}

	// Valid password + valid TOTP code -> 200 OK.
	okRec := doReq(ownerCookie, "", http.MethodPost, "/api/v1/auth/2fa/disable", `{"password":"ownerpass123","current_code":"`+nowCode+`"}`)
	if okRec.Code != http.StatusOK || !strings.Contains(okRec.Body.String(), `"totp_enabled":false`) {
		t.Fatalf("valid disable 2FA = %d %s, want 200 totp_enabled:false", okRec.Code, okRec.Body.String())
	}

	// /api/v1/auth/me now reports totp_enabled=false.
	meRec := doReq(ownerCookie, "", http.MethodGet, "/api/v1/auth/me", "")
	if meRec.Code != http.StatusOK || !strings.Contains(meRec.Body.String(), `"totp_enabled":false`) {
		t.Fatalf("GET /auth/me after disable = %d %s", meRec.Code, meRec.Body.String())
	}

	// Member without 2FA enabled gets 400 (not 403), proving non-owners can manage their own 2FA.
	if rec := doReq(memberCookie, "", http.MethodPost, "/api/v1/auth/2fa/disable", `{"password":"x","current_code":"000000"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("member disable when 2FA off = %d %s, want 400", rec.Code, rec.Body.String())
	}
}
