package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
)

// An export link works from anywhere until it is revoked, so being on the home network is not enough
// to create one.
func TestExportLinkNeedsASignedInOwner(t *testing.T) {
	srv, _ := newHouseholdBypassServer(t)
	h := srv.Handler()
	call := func(path, body string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, lanRequest(http.MethodPost, path, body, cookies...))
		return rec
	}
	const tokens = "/api/v1/iptv/export/tokens"
	if rec := call(tokens, `{"name":"TV"}`); rec.Code != http.StatusForbidden {
		t.Errorf("create through local bypass = %d %s, want 403", rec.Code, rec.Body.String())
	}
	login := call("/api/v1/auth/login", `{"username":"owner1","password":"StrongPass123!"}`)
	session := cookieNamed(login, auth.SessionCookieName)
	if session == nil {
		t.Fatalf("owner login = %d %s", login.Code, login.Body.String())
	}
	if rec := call(tokens, `{"name":"TV"}`, session); rec.Code != http.StatusCreated {
		t.Errorf("create as the signed-in owner = %d %s, want 201", rec.Code, rec.Body.String())
	}
	srv.setAuthMode("no_auth")
	if rec := call(tokens, `{"name":"TV"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("create while login is off = %d %s, want 400", rec.Code, rec.Body.String())
	}
}
