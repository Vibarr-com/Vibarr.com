package auth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func requireStatus(t *testing.T, svc *Service, method string, cookie string) (int, string, bool) {
	t.Helper()
	reached := false
	h := svc.Require(func(w http.ResponseWriter, r *http.Request) {
		reached = true
		w.WriteHeader(http.StatusNoContent)
	})
	req := httptest.NewRequest(method, "/api/v1/player/progress", strings.NewReader(`{}`))
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: SessionCookieName, Value: cookie})
	}
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec.Code, rec.Body.String(), reached
}

func TestHeaderSignedInKidReachesHandlersLikeACookieSession(t *testing.T) {
	f := newPasskeyFixture(t)
	if code, body, reached := requireStatus(t, f.svc, http.MethodPut, f.session(f.kid)); !reached {
		t.Fatalf("control: kid with a cookie session stopped before the handler: %d %s", code, body)
	}

	f.svc.SetFallbackResolver(func(r *http.Request) (*User, error) {
		u, err := f.svc.LookupActiveUserByUsername(r.Context(), f.kid.Username)
		if err != nil {
			return nil, err
		}
		u.AuthMethod = "proxy"
		return u, nil
	})
	for _, method := range []string{http.MethodPut, http.MethodPost, http.MethodPatch, http.MethodDelete} {
		if code, body, reached := requireStatus(t, f.svc, method, ""); !reached {
			t.Fatalf("%s by a kid signed in through the proxy header stopped before the handler: %d %s", method, code, body)
		}
	}
}

func TestFallbackIdentityWithoutAccountStaysReadOnly(t *testing.T) {
	f := newPasskeyFixture(t)
	f.svc.SetFallbackResolver(func(*http.Request) (*User, error) {
		return &User{Username: "visitor", Role: "member", AuthMethod: "proxy", Scopes: []string{ScopeRead}}, nil
	})
	if code, _, reached := requireStatus(t, f.svc, http.MethodGet, ""); !reached {
		t.Fatalf("read by an account-less identity = %d, want it to reach the handler", code)
	}
	for _, method := range []string{http.MethodPut, http.MethodPost, http.MethodPatch, http.MethodDelete} {
		code, body, reached := requireStatus(t, f.svc, method, "")
		if reached || code != http.StatusForbidden {
			t.Fatalf("%s by an account-less read-only identity = %d %s (reached handler: %v), want 403", method, code, body, reached)
		}
	}
}
