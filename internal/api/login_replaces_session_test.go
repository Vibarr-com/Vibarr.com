package api_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
	pt "github.com/vibarr/vibarr/internal/auth/passkeytest"
)

// Signing in from a browser that is already signed in replaces its cookie, so the session that
// cookie named can no longer be signed out from that browser. It ends on the server instead.
func TestSigningInAgainEndsTheSessionTheBrowserAlreadyHeld(t *testing.T) {
	p := newPasskeyAPI(t)
	me := func(c *http.Cookie) int { return p.do("GET", "/api/v1/auth/me", "", nil, c).Code }

	wrong := p.do("POST", "/api/v1/auth/login", pkOrigin, map[string]string{"username": "alice", "password": "not-the-password"}, p.owner)
	if wrong.Code != http.StatusUnauthorized {
		t.Fatalf("sign-in with a wrong password = %d, want 401", wrong.Code)
	}
	if me(p.owner) != http.StatusOK {
		t.Fatal("a failed sign-in ended the session the browser held")
	}

	// A parent's browser switches to another account without signing out first.
	login := p.do("POST", "/api/v1/auth/login", pkOrigin, map[string]string{"username": "alice", "password": "memberpass123"}, p.owner)
	if login.Code != http.StatusOK {
		t.Fatalf("password sign-in = %d %s", login.Code, login.Body.String())
	}
	fresh := cookieNamed(login, auth.SessionCookieName)
	if fresh == nil || fresh.Value == p.owner.Value {
		t.Fatalf("sign-in did not issue a new session: %+v", fresh)
	}
	if me(p.owner) != http.StatusUnauthorized {
		t.Fatal("the session the browser held before signing in again is still valid")
	}
	if me(fresh) != http.StatusOK || me(p.member) != http.StatusOK {
		t.Fatal("the new session, or the account's session in another browser, was ended")
	}

	// The same holds for a passkey sign-in.
	a := pt.New(t, pt.ES256)
	p.register(p.member, "memberpass123", pkOrigin, pkRPID, a, "Laptop")
	rec := p.signInHolding(fresh, a)
	if rec.Code != http.StatusOK {
		t.Fatalf("passkey sign-in = %d %s", rec.Code, rec.Body.String())
	}
	if me(fresh) != http.StatusUnauthorized {
		t.Fatal("the session the browser held before the passkey sign-in is still valid")
	}
	if me(cookieNamed(rec, auth.SessionCookieName)) != http.StatusOK || me(p.member) != http.StatusOK {
		t.Fatal("the passkey session, or the account's session in another browser, was ended")
	}
}

// signInHolding runs a passkey sign-in from a browser that still holds a session cookie.
func (p *passkeyAPI) signInHolding(held *http.Cookie, a *pt.Authenticator) *httptest.ResponseRecorder {
	p.t.Helper()
	begin := p.do("POST", "/api/v1/auth/passkeys/login/begin", pkOrigin, nil, held)
	if begin.Code != http.StatusOK {
		p.t.Fatalf("login/begin = %d %s", begin.Code, begin.Body.String())
	}
	opts := decodePasskeyBody(p.t, begin)
	cred := a.Assert(pkRPID, pkOrigin, unb64(p.t, opts["publicKey"].(map[string]any)["challenge"]))
	return p.do("POST", "/api/v1/auth/passkeys/login/finish", pkOrigin,
		map[string]any{"ceremony": opts["ceremony"], "credential": cred.JSON()}, cookieNamed(begin, "vibarr_passkey"), held)
}
