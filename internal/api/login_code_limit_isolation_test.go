package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The count of wrong sign-in codes for an account is kept apart from the count of failed
// sign-ins by name, so nobody can fill it by signing in under a made-up name.
func TestSignInNameCannotFillAnotherAccountsCodeLimit(t *testing.T) {
	_, h, _ := newCrossSiteServer(t)
	login := func(peer, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(body))
		req.RemoteAddr = peer
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	for i := 0; i < userMaxFailures+5; i++ {
		login(fmt.Sprintf("203.0.113.%d:40000", i+1), `{"username":"2fa:owner","password":"wrong-guess"}`)
	}
	rec := login("198.51.100.7:40000", `{"username":"owner","password":"ownerpass123","totp_code":"000000"}`)
	if rec.Code == http.StatusTooManyRequests {
		t.Fatalf("owner sign-in with a code = 429 %s after failed sign-ins under another name", rec.Body.String())
	}
}

func TestCodeLimitIsSeparateFromNameLimit(t *testing.T) {
	l := newLoginRateLimiter()
	for i := 0; i < userMaxFailures; i++ {
		l.RecordFailure(fmt.Sprintf("203.0.113.%d", i+1), "2fa:owner")
	}
	if ok, _ := l.CheckUserLimit("2fa:owner"); !ok {
		t.Fatal("failed sign-ins under the name \"2fa:owner\" closed the code limit of the account \"owner\"")
	}
	for i := 0; i < userMaxFailures; i++ {
		l.RecordUserFailure("2fa:owner")
	}
	if ok, _ := l.CheckUserLimit("2fa:owner"); ok {
		t.Fatal("the code limit no longer closes after its own failures")
	}
	if ok, _ := l.Allow("198.51.100.7", "owner"); !ok {
		t.Fatal("wrong codes closed the sign-in limit by name")
	}
	l.ForgiveAndResetUser("198.51.100.7", "owner", "owner")
	if ok, _ := l.CheckUserLimit("2fa:owner"); !ok {
		t.Fatal("a successful sign-in did not clear the account's code limit")
	}
}
