package api

import (
	"net/http"
	"testing"
)

func TestLockdownStopsSignedInMembers(t *testing.T) {
	env := newSupporterTestEnv(t)
	owner := []*http.Cookie{env.ownerCookie}
	lock := func(on bool) {
		t.Helper()
		if st, raw, _ := env.doJSON(http.MethodPost, "/api/v1/security/lockdown", map[string]any{"enabled": on, "kick_sessions": false}, owner); st != http.StatusOK {
			t.Fatalf("lockdown %v = %d %s", on, st, raw)
		}
	}
	lock(true)
	ask := map[string]any{"media_type": "movie", "tmdb_id": 603, "title": "The Matrix", "year": 1999}
	for name, c := range map[string]*http.Cookie{"member": env.memCookie, "kid": env.kidCookie} {
		who := []*http.Cookie{c}
		for _, call := range []struct {
			method, path string
			body         any
			want         int
		}{
			{http.MethodPost, "/api/v1/requests", ask, http.StatusLocked},
			{http.MethodPost, "/api/v1/connect/qr", map[string]any{}, http.StatusLocked},
			{http.MethodGet, "/api/v1/requests", nil, http.StatusLocked},
			{http.MethodGet, "/api/v1/auth/me", nil, http.StatusOK},
			{http.MethodGet, "/api/v1/system/announcement", nil, http.StatusOK},
			{http.MethodGet, "/api/v1/supporter/public", nil, http.StatusOK},
		} {
			if st, raw, _ := env.doJSON(call.method, call.path, call.body, who); st != call.want {
				t.Errorf("%s %s %s in lockdown = %d %.200s, want %d", name, call.method, call.path, st, raw, call.want)
			}
		}
	}
	if st, _, _ := env.doJSON(http.MethodGet, "/api/v1/requests", nil, owner); st != http.StatusOK {
		t.Errorf("owner in lockdown = %d, want 200", st)
	}

	// A household account that signs in through a proxy has no session to end, so it is stopped here.
	env.srv.setAuthMode("proxy_auth")
	proxied := map[string]string{"Remote-User": "alice"}
	if st, _, _ := env.doRaw(http.MethodGet, "/api/v1/auth/me", nil, proxied, nil); st != http.StatusOK {
		t.Fatalf("proxy sign-in = %d, want 200", st)
	}
	if st, raw, _ := env.doRaw(http.MethodPost, "/api/v1/requests", []byte(`{"media_type":"movie","tmdb_id":603,"title":"The Matrix","year":1999}`), proxied, nil); st != http.StatusLocked {
		t.Errorf("proxy member request in lockdown = %d %.200s, want 423", st, raw)
	}

	lock(false)
	if st, _, _ := env.doJSON(http.MethodGet, "/api/v1/requests", nil, []*http.Cookie{env.memCookie}); st != http.StatusOK {
		t.Errorf("member after lockdown = %d, want 200", st)
	}
	if st, _, _ := env.doJSON(http.MethodPost, "/api/v1/auth/logout", nil, []*http.Cookie{env.memCookie}); st >= 400 {
		t.Errorf("member logout = %d", st)
	}
}
