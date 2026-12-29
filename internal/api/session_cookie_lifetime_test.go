package api

import (
	"net/http"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
)

func TestSignInOutlivesTheBrowserUnlessItIsShared(t *testing.T) {
	env := newSupporterTestEnv(t)
	signIn := func(cookies ...*http.Cookie) *http.Cookie {
		t.Helper()
		st, raw, got := env.doJSON(http.MethodPost, "/api/v1/auth/login", map[string]any{"username": "alice", "password": "AlicePassword123!"}, cookies)
		c := findCookieByName(got, auth.SessionCookieName)
		if st != http.StatusOK || c == nil {
			t.Fatalf("sign in = %d %s", st, raw)
		}
		return c
	}
	whole := int(env.srv.auth.SessionTTL().Seconds())
	if c := signIn(); c.MaxAge != whole || !c.HttpOnly {
		t.Errorf("sign-in cookie lasts %d s (HttpOnly %v), want the %d s of the session", c.MaxAge, c.HttpOnly, whole)
	}
	if env.ownerCookie.MaxAge != whole {
		t.Errorf("the cookie from first setup lasts %d s, want %d", env.ownerCookie.MaxAge, whole)
	}

	st, raw, got := env.doJSON(http.MethodPost, "/api/v1/auth/household/enroll", nil, []*http.Cookie{env.ownerCookie})
	browser := findCookieByName(got, HouseholdEnrollCookieName)
	if st != http.StatusOK || browser == nil {
		t.Fatalf("enroll = %d %s", st, raw)
	}
	if c := findCookieByName(got, auth.SessionCookieName); c == nil || c.Value != env.ownerCookie.Value || c.MaxAge != 0 {
		t.Errorf("the owner's sign-in was not limited when the browser became shared: %+v", c)
	}
	if c := signIn(browser); c.MaxAge != 0 {
		t.Errorf("password sign-in on a shared browser lasts %d s, want until it closes", c.MaxAge)
	}
	if c := env.pinSession(env.memberID, signIn(), "AlicePassword123!"); c.MaxAge != 0 {
		t.Errorf("a profile opened on a shared browser lasts %d s, want until it closes", c.MaxAge)
	}
}
