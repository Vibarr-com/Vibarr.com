package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

func TestRecoveryKeyLoginSetsRecoveredFlagAndPublishesAuditEvent(t *testing.T) {
	srv, _, dbm, ownerC, _, _, _ := setupMCPRBACServer(t)
	h := srv.Handler()
	jsonHdr := map[string]string{"Content-Type": "application/json"}
	const addr = "203.0.113.55:5000"

	// Enroll 2FA and generate an emergency recovery key.
	rr := doAs(h, http.MethodPost, "/api/v1/auth/2fa/setup", `{"password":"ownerpass123"}`, addr, ownerC, jsonHdr)
	if rr.Code != http.StatusOK {
		t.Fatalf("2fa setup = %d: %s", rr.Code, rr.Body.String())
	}
	var setup struct {
		Secret string `json:"secret"`
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &setup)
	code := authenticatorCode(t, setup.Secret, time.Now().UTC().Add(-30*time.Second))
	rr = doAs(h, http.MethodPost, "/api/v1/auth/2fa/verify", `{"code":"`+code+`"}`, addr, ownerC, jsonHdr)
	if rr.Code != http.StatusOK {
		t.Fatalf("2fa verify = %d: %s", rr.Code, rr.Body.String())
	}

	// With 2FA enabled, password alone must not be enough to generate a recovery key.
	rr = doAs(h, http.MethodPost, "/api/v1/auth/recovery-key/generate", `{"password":"ownerpass123"}`, addr, ownerC, jsonHdr)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("password-only recovery-key generate with 2FA enabled = %d, want 403: %s", rr.Code, rr.Body.String())
	}

	totpCode := authenticatorCode(t, setup.Secret, time.Now().UTC())
	rr = doAs(h, http.MethodPost, "/api/v1/auth/recovery-key/generate", `{"password":"ownerpass123","totp_code":"`+totpCode+`"}`, addr, ownerC, jsonHdr)
	if rr.Code != http.StatusOK {
		t.Fatalf("recovery-key generate = %d: %s", rr.Code, rr.Body.String())
	}
	var rec struct {
		RecoveryKey string `json:"recovery_key"`
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &rec)
	if rec.RecoveryKey == "" {
		t.Fatal("expected non-empty recovery_key")
	}

	// Sign in using the recovery key instead of an authenticator code.
	rr = doAs(h, http.MethodPost, "/api/v1/auth/login",
		`{"username":"owner","password":"ownerpass123","totp_code":"`+rec.RecoveryKey+`"}`,
		addr, nil, jsonHdr)
	if rr.Code != http.StatusOK {
		t.Fatalf("recovery login = %d: %s", rr.Code, rr.Body.String())
	}
	var loginResp struct {
		RecoveredWithKey bool `json:"recovered_with_key"`
		TOTPEnabled      bool `json:"totp_enabled"`
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &loginResp)
	if !loginResp.RecoveredWithKey {
		t.Fatalf("expected recovered_with_key=true on recovery key login, got body: %s", rr.Body.String())
	}
	if loginResp.TOTPEnabled {
		t.Fatalf("expected totp_enabled=false after recovery key burn")
	}

	// Verify an auth.recovery_key_used audit event was recorded in activity.db.
	var count int
	if err := dbm.Activity.QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM events WHERE type = 'auth.recovery_key_used'`,
	).Scan(&count); err != nil {
		t.Fatalf("query events: %v", err)
	}
	if count != 1 {
		t.Fatalf("expected 1 auth.recovery_key_used event, got %d", count)
	}
}
