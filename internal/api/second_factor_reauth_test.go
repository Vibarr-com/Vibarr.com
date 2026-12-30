package api_test

import (
	"context"
	"encoding/base32"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
)

// authenticatorCode computes the 6-digit code an authenticator app shows for secret at a time.
func authenticatorCode(t *testing.T, secret string, at time.Time) string {
	t.Helper()
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(secret)
	if err != nil {
		t.Fatal(err)
	}
	return auth.ComputeTOTP(key, at.Unix()/30)
}

// An API key is a credential for automation: it must not be able to enrol or replace its owner's
// authenticator or recovery key, which would lock the owner out of password sign-in.
func TestAPIKeyCannotChangeItsOwnersSecondFactor(t *testing.T) {
	srv, authSvc, _, _, _, _, ownerID := setupMCPRBACServer(t)
	h := srv.Handler()
	for _, scopes := range [][]string{{auth.ScopeWrite}, {auth.ScopeAdmin}} {
		_, key, err := authSvc.CreateAPIKey(context.Background(), ownerID, "automation", scopes)
		if err != nil {
			t.Fatal(err)
		}
		hdr := map[string]string{"X-Api-Key": key, "Content-Type": "application/json"}
		for _, path := range []string{"/api/v1/auth/2fa/setup", "/api/v1/auth/2fa/verify", "/api/v1/auth/recovery-key/generate"} {
			rr := doAs(h, http.MethodPost, path, `{"code":"000000"}`, "203.0.113.9:4000", nil, hdr)
			if rr.Code != http.StatusForbidden {
				t.Errorf("API key %v POST %s = %d, want 403: %s", scopes, path, rr.Code, rr.Body.String())
			}
		}
	}
}

// Once an authenticator is active, a signed-in session alone must not be enough to replace it:
// the current code is required, so a borrowed or stolen session cannot swap in its own device.
func TestReplacingAnActiveAuthenticatorNeedsTheCurrentCode(t *testing.T) {
	srv, authSvc, _, ownerC, _, _, _ := setupMCPRBACServer(t)
	h := srv.Handler()
	jsonHdr := map[string]string{"Content-Type": "application/json"}
	const addr = "203.0.113.9:4000"

	// First enrolment needs the current password (no authenticator exists yet).
	rr := doAs(h, http.MethodPost, "/api/v1/auth/2fa/setup", `{"password":"ownerpass123"}`, addr, ownerC, jsonHdr)
	if rr.Code != http.StatusOK {
		t.Fatalf("first setup = %d: %s", rr.Code, rr.Body.String())
	}
	var first struct {
		Secret string `json:"secret"`
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &first)
	now := time.Now().UTC()
	rr = doAs(h, http.MethodPost, "/api/v1/auth/2fa/verify", `{"code":"`+authenticatorCode(t, first.Secret, now.Add(-30*time.Second))+`"}`, addr, ownerC, jsonHdr)
	if rr.Code != http.StatusOK {
		t.Fatalf("first verify = %d: %s", rr.Code, rr.Body.String())
	}

	// Replacing it without the current code is refused, and the saved authenticator still works.
	for _, body := range []string{"", `{}`, `{"current_code":"000000"}`} {
		rr = doAs(h, http.MethodPost, "/api/v1/auth/2fa/setup", body, addr, ownerC, jsonHdr)
		if rr.Code != http.StatusForbidden {
			t.Errorf("setup with body %q while an authenticator is active = %d, want 403: %s", body, rr.Code, rr.Body.String())
		}
	}
	if _, _, err := authSvc.AuthenticateWithTOTP(context.Background(), "owner", "ownerpass123", authenticatorCode(t, first.Secret, now)); err != nil {
		t.Fatalf("saved authenticator stopped working: %v", err)
	}

	// With the current code the replacement goes through.
	rr = doAs(h, http.MethodPost, "/api/v1/auth/2fa/setup", `{"current_code":"`+authenticatorCode(t, first.Secret, now.Add(30*time.Second))+`"}`, addr, ownerC, jsonHdr)
	if rr.Code != http.StatusOK {
		t.Fatalf("setup with the current code = %d: %s", rr.Code, rr.Body.String())
	}
}

func TestFirstAuthenticatorAndRecoveryKeyNeedCurrentPassword(t *testing.T) {
	srv, _, _, ownerC, _, _, _ := setupMCPRBACServer(t)
	h := srv.Handler()
	jsonHdr := map[string]string{"Content-Type": "application/json"}
	const addr = "203.0.113.9:4000"
	for _, path := range []string{"/api/v1/auth/2fa/setup", "/api/v1/auth/recovery-key/generate"} {
		for _, body := range []string{"", `{}`, `{"password":"wrong-password"}`} {
			rr := doAs(h, http.MethodPost, path, body, addr, ownerC, jsonHdr)
			if rr.Code != http.StatusForbidden {
				t.Errorf("POST %s with body %q = %d, want 403: %s", path, body, rr.Code, rr.Body.String())
			}
		}
		rr := doAs(h, http.MethodPost, path, `{"password":"ownerpass123"}`, addr, ownerC, jsonHdr)
		if rr.Code != http.StatusOK {
			t.Errorf("POST %s with the password = %d, want 200: %s", path, rr.Code, rr.Body.String())
		}
	}
}
