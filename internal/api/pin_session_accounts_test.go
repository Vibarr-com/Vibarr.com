package api

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
)

// pinSession sets a household PIN for the account and returns the cookie of a profile opened with it.
func (e *supporterTestEnv) pinSession(userID int64, own *http.Cookie, password string) *http.Cookie {
	e.t.Helper()
	st, body, cookies := e.doJSON(http.MethodPost, "/api/v1/auth/household/enroll", nil, []*http.Cookie{e.ownerCookie})
	browser := findCookieByName(cookies, HouseholdEnrollCookieName)
	if st != http.StatusOK || browser == nil {
		e.t.Fatalf("enroll = %d %s", st, body)
	}
	if st, body, _ := e.doJSON(http.MethodPut, "/api/v1/auth/pin", map[string]any{"pin": "7391", "password": password}, []*http.Cookie{own}); st != http.StatusOK {
		e.t.Fatalf("set PIN = %d %s", st, body)
	}
	st, body, cookies = e.doJSON(http.MethodPost, "/api/v1/auth/household/switch", map[string]any{"user_id": userID, "pin": "7391"}, []*http.Cookie{browser})
	session := findCookieByName(cookies, auth.SessionCookieName)
	if st != http.StatusOK || session == nil {
		e.t.Fatalf("switch profile = %d %s", st, body)
	}
	return session
}

func TestHouseholdPINCannotManageAccounts(t *testing.T) {
	env := newSupporterTestEnv(t)
	pin := env.pinSession(env.ownerID, env.ownerCookie, "OwnerPassword123!")
	member := fmt.Sprintf("/api/v1/users/%d", env.memberID)
	for _, c := range []struct {
		method, path string
		body         map[string]any
		signedIn     int
	}{
		{http.MethodPost, "/api/v1/users", map[string]any{"username": "friend", "password": "FriendPass123!", "role": "member"}, http.StatusCreated},
		{http.MethodPatch, member, map[string]any{"can_download": true}, http.StatusOK},
		{http.MethodPost, member + "/password", map[string]any{"new_password": "TakenOver123!"}, http.StatusOK},
		{http.MethodPost, "/api/v1/users/invites", map[string]any{"role": "member"}, http.StatusCreated},
		{http.MethodDelete, member, nil, http.StatusOK},
	} {
		if st, body, _ := env.doJSON(c.method, c.path, c.body, []*http.Cookie{pin}); st != http.StatusForbidden {
			t.Errorf("%s %s with a household PIN = %d %s, want 403", c.method, c.path, st, body)
			continue
		}
		if st, body, _ := env.doJSON(c.method, c.path, c.body, []*http.Cookie{env.ownerCookie}); st != c.signedIn {
			t.Errorf("%s %s with the owner password = %d %s, want %d", c.method, c.path, st, body, c.signedIn)
		}
	}
}
