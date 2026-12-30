package api_test

import (
	"net/http"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
	pt "github.com/vibarr/vibarr/internal/auth/passkeytest"
)

// A passkey is removed when its device is lost or no longer trusted, so the sessions that device
// may have opened have to end with it. The browser doing the removal stays signed in.
func TestRemovingAPasskeySignsOutTheAccountsOtherSessions(t *testing.T) {
	p := newPasskeyAPI(t)
	a := pt.New(t, pt.ES256)
	stored := p.register(p.member, "memberpass123", pkOrigin, pkRPID, a, "Lost phone")

	rec := p.signIn(pkOrigin, pkRPID, a, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("passkey sign-in = %d %s", rec.Code, rec.Body.String())
	}
	fromPasskey := cookieNamed(rec, auth.SessionCookieName)
	if me := p.do("GET", "/api/v1/auth/me", "", nil, fromPasskey); me.Code != http.StatusOK {
		t.Fatalf("session opened with the passkey = %d, want 200 before removal", me.Code)
	}

	path := "/api/v1/auth/passkeys/" + jsonNumber(stored["id"].(float64))
	del := p.do("DELETE", path, pkOrigin, nil, p.member)
	if del.Code != http.StatusOK {
		t.Fatalf("remove = %d %s", del.Code, del.Body.String())
	}
	if got := decodePasskeyBody(t, del)["other_sessions_signed_out"]; got != float64(1) {
		t.Fatalf("other_sessions_signed_out = %v, want 1", got)
	}
	if me := p.do("GET", "/api/v1/auth/me", "", nil, fromPasskey); me.Code != http.StatusUnauthorized {
		t.Fatalf("session opened with the removed passkey = %d, want 401", me.Code)
	}
	if me := p.do("GET", "/api/v1/auth/me", "", nil, p.member); me.Code != http.StatusOK {
		t.Fatalf("the browser that removed the passkey = %d, want it to stay signed in", me.Code)
	}
	if me := p.do("GET", "/api/v1/auth/me", "", nil, p.owner); me.Code != http.StatusOK {
		t.Fatalf("another account's session = %d, want it untouched", me.Code)
	}
}
