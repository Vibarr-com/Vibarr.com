package api_test

import (
	"encoding/base32"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
)

func TestOwnerCanReplaceActiveAuthenticatorWithCurrentCode(t *testing.T) {
	h := newAccountHousehold(t)

	// 1. Enable initial 2FA with current password.
	st, body := h.do(h.owner, http.MethodPost, "/api/v1/auth/2fa/setup", `{"password":"`+accountOwnerPassword+`"}`)
	if st != http.StatusOK {
		t.Fatalf("initial 2fa setup = %d %s, want 200", st, body)
	}
	var setup1 struct {
		Secret string `json:"secret"`
	}
	if err := json.Unmarshal([]byte(body), &setup1); err != nil || setup1.Secret == "" {
		t.Fatalf("parse initial setup: %v %s", err, body)
	}
	raw1, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(setup1.Secret)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	code1Prev := auth.ComputeTOTP(raw1, now.Add(-30*time.Second).Unix()/30)
	if st, body = h.do(h.owner, http.MethodPost, "/api/v1/auth/2fa/verify", `{"code":"`+code1Prev+`"}`); st != http.StatusOK {
		t.Fatalf("initial 2fa verify = %d %s, want 200", st, body)
	}

	// 2. Attempting to replace without current_code is refused with 403 current_code_required.
	st, body = h.do(h.owner, http.MethodPost, "/api/v1/auth/2fa/setup", `{}`)
	if st != http.StatusForbidden {
		t.Fatalf("replace without current_code = %d %s, want 403", st, body)
	}

	// 3. Replacing with a fresh current_code from the active authenticator issues a new secret.
	code1Now := auth.ComputeTOTP(raw1, now.Unix()/30)
	st, body = h.do(h.owner, http.MethodPost, "/api/v1/auth/2fa/setup", `{"current_code":"`+code1Now+`"}`)
	if st != http.StatusOK {
		t.Fatalf("replace 2fa setup with current_code = %d %s, want 200", st, body)
	}
	var setup2 struct {
		Secret string `json:"secret"`
	}
	if err := json.Unmarshal([]byte(body), &setup2); err != nil || setup2.Secret == "" || setup2.Secret == setup1.Secret {
		t.Fatalf("expected new secret on replace, got %q (old %q)", setup2.Secret, setup1.Secret)
	}

	// 4. Verifying with a code from the new secret activates the replacement authenticator.
	raw2, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(setup2.Secret)
	if err != nil {
		t.Fatal(err)
	}
	code2Now := auth.ComputeTOTP(raw2, now.Unix()/30)
	if st, body = h.do(h.owner, http.MethodPost, "/api/v1/auth/2fa/verify", `{"code":"`+code2Now+`"}`); st != http.StatusOK {
		t.Fatalf("verify replacement 2fa = %d %s, want 200", st, body)
	}
}
