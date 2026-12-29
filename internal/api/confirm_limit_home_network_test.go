package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
)

// Failed sign-ins from outside close the limit for the owner's name. At home the owner must
// still be able to confirm the password to turn on two-factor sign-in or change the password,
// which is exactly what they need to do while someone is guessing.
func TestOutsideSignInFailuresDoNotBlockAccountSecurityAtHome(t *testing.T) {
	_, h, session := newCrossSiteServer(t)
	for i := 0; i < userMaxFailures+5; i++ {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"username":"owner","password":"wrong-guess"}`))
		req.RemoteAddr = fmt.Sprintf("203.0.113.%d:40000", i+1)
		h.ServeHTTP(httptest.NewRecorder(), req)
	}
	atHome := func(path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "http://192.168.1.10:9705"+path, strings.NewReader(body))
		req.RemoteAddr = "192.168.1.20:51234"
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: session})
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	if rec := atHome("/api/v1/auth/2fa/setup", `{"password":"ownerpass123"}`); rec.Code != http.StatusOK {
		t.Errorf("two-factor setup at home = %d %s, want 200", rec.Code, rec.Body.String())
	}
	if rec := atHome("/api/v1/auth/password", `{"current_password":"ownerpass123","new_password":"A-new-passphrase-2026"}`); rec.Code != http.StatusOK {
		t.Errorf("password change at home = %d %s, want 200", rec.Code, rec.Body.String())
	}

	// From outside the name limit still applies to the same confirmation.
	for i := 0; i <= userMaxFailures; i++ {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/2fa/setup", strings.NewReader(`{"password":"wrong-guess"}`))
		req.RemoteAddr = fmt.Sprintf("198.51.100.%d:40000", i+1)
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: session})
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if i == userMaxFailures && rec.Code != http.StatusTooManyRequests {
			t.Errorf("confirmation from outside after %d wrong passwords = %d, want 429", i, rec.Code)
		}
	}
}
