package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestStreamStillAuthorizedRespectsLockdown(t *testing.T) {
	env := newSupporterTestEnv(t)

	makeReq := func(c *http.Cookie) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/events", nil)
		r.AddCookie(c)
		return r
	}

	if !env.srv.streamStillAuthorized(makeReq(env.memCookie), false, "member") {
		t.Fatal("member stream should be authorized before lockdown")
	}
	if !env.srv.streamStillAuthorized(makeReq(env.ownerCookie), false, "owner") {
		t.Fatal("owner stream should be authorized before lockdown")
	}

	// Enable lockdown mode.
	st, raw, _ := env.doJSON(http.MethodPost, "/api/v1/security/lockdown", map[string]any{
		"enabled":       true,
		"reason":        "maintenance",
		"kick_sessions": false,
	}, []*http.Cookie{env.ownerCookie})
	if st != http.StatusOK {
		t.Fatalf("enable lockdown = %d %s", st, string(raw))
	}

	if env.srv.streamStillAuthorized(makeReq(env.memCookie), false, "member") {
		t.Fatal("member stream must be rejected while lockdown is enabled")
	}
	if !env.srv.streamStillAuthorized(makeReq(env.ownerCookie), false, "owner") {
		t.Fatal("owner stream must remain authorized while lockdown is enabled")
	}
	if !env.srv.streamStillAuthorized(makeReq(env.ownerCookie), true, "owner") {
		t.Fatal("owner-only stream must remain authorized while lockdown is enabled")
	}
}
