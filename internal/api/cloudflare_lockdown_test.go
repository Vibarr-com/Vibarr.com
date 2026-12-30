package api

import (
	"net/http"
	"testing"
)

func TestLockdownStopsCloudflareSignInForEveryoneButTheOwner(t *testing.T) {
	f := newCloudflareFixture(t)
	f.enableIdentity(`[{"email":"mum@example.com","user_id":` + jsonInt(f.ids["member"]) + `},{"email":"me@example.com","user_id":` + jsonInt(f.ids["owner"]) + `}]`)
	lockdown := func(body string) {
		t.Helper()
		if rec := f.do(http.MethodPost, "/api/v1/security/lockdown", body, cfLoopback, f.owner, nil); rec.Code != http.StatusOK {
			t.Fatalf("lockdown %s: %d %s", body, rec.Code, rec.Body.String())
		}
	}

	if code, _, role := f.whoAmI("mum@example.com"); code != http.StatusOK || role != "member" {
		t.Fatalf("member before lockdown = %d %q", code, role)
	}
	lockdown(`{"enabled":true,"kick_sessions":true}`)
	if code, name, _ := f.whoAmI("mum@example.com"); code != http.StatusUnauthorized {
		t.Fatalf("member during lockdown = %d %q, want 401", code, name)
	}
	if code, _, role := f.whoAmI("me@example.com"); code != http.StatusOK || role != "owner" {
		t.Fatalf("owner during lockdown = %d %q", code, role)
	}

	// Without a sign-in requirement the next method would make the member the owner.
	f.s.setAuthMode("no_auth")
	if _, _, role := f.whoAmI("mum@example.com"); role == "owner" {
		t.Fatal("a locked-out member was signed in as the owner")
	}
	f.s.setAuthMode("login")

	lockdown(`{"enabled":false}`)
	if code, _, role := f.whoAmI("mum@example.com"); code != http.StatusOK || role != "member" {
		t.Fatalf("member after lockdown = %d %q", code, role)
	}
}
