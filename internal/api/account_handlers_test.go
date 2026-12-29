package api_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// accountHousehold is a test instance with an owner, a member and a kid, each with a browser session.
type accountHousehold struct {
	t      *testing.T
	base   string
	owner  *http.Cookie
	member *http.Cookie
	kid    *http.Cookie
	ids    map[string]int
}

const (
	accountOwnerPassword = "OwnerPassword1!"
	accountUserPassword  = "UserPassword1!"
)

func newAccountHousehold(t *testing.T) *accountHousehold {
	t.Helper()
	_, ts := newTestServer(t)
	return newAccountHouseholdOn(t, ts)
}

func newAccountHouseholdOn(t *testing.T, ts *httptest.Server) *accountHousehold {
	t.Helper()
	h := &accountHousehold{t: t, base: ts.URL, ids: map[string]int{}}
	resp, err := http.Post(h.base+"/api/v1/auth/setup", "application/json", strings.NewReader(fmt.Sprintf(`{"setup_token":"api-tests-setup-token","username":"admin","password":%q}`, accountOwnerPassword)))
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("setup failed: %v", err)
	}
	h.owner = resp.Cookies()[0]
	resp.Body.Close()
	for name, role := range map[string]string{"viewer": "member", "kiddo": "kid"} {
		st, body := h.do(h.owner, "POST", "/api/v1/users", fmt.Sprintf(`{"username":%q,"password":%q,"role":%q}`, name, accountUserPassword, role))
		if st != http.StatusCreated {
			t.Fatalf("create %s: %d %s", role, st, body)
		}
		var id int
		if _, err := fmt.Sscanf(body[strings.Index(body, `"id":`):], `"id":%d`, &id); err != nil {
			t.Fatalf("user id missing in %s", body)
		}
		h.ids[name] = id
	}
	h.member = h.login("viewer", accountUserPassword)
	h.kid = h.login("kiddo", accountUserPassword)
	return h
}

func (h *accountHousehold) tryLogin(username, password string) (*http.Cookie, int) {
	h.t.Helper()
	resp, err := http.Post(h.base+"/api/v1/auth/login", "application/json", strings.NewReader(fmt.Sprintf(`{"username":%q,"password":%q}`, username, password)))
	if err != nil {
		h.t.Fatalf("login %s: %v", username, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || len(resp.Cookies()) == 0 {
		return nil, resp.StatusCode
	}
	return resp.Cookies()[0], resp.StatusCode
}

func (h *accountHousehold) login(username, password string) *http.Cookie {
	h.t.Helper()
	c, st := h.tryLogin(username, password)
	if c == nil {
		h.t.Fatalf("login %s failed with %d", username, st)
	}
	return c
}

func (h *accountHousehold) do(c *http.Cookie, method, path, body string) (int, string) {
	h.t.Helper()
	req, _ := http.NewRequest(method, h.base+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if c != nil {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func (h *accountHousehold) signedIn(c *http.Cookie) bool {
	st, _ := h.do(c, "GET", "/api/v1/auth/me", "")
	return st == http.StatusOK
}

func TestChangeOwnPasswordByRole(t *testing.T) {
	h := newAccountHousehold(t)
	change := func(c *http.Cookie, current, next string) (int, string) {
		return h.do(c, "POST", "/api/v1/auth/password", fmt.Sprintf(`{"current_password":%q,"new_password":%q}`, current, next))
	}

	if st, _ := change(nil, accountOwnerPassword, "AnonymousPass1!"); st != http.StatusUnauthorized {
		t.Fatalf("anonymous: expected 401, got %d", st)
	}
	if st, body := change(h.kid, accountUserPassword, "KidChosenPass1!"); st != http.StatusForbidden {
		t.Fatalf("kid: expected 403, got %d %s", st, body)
	}
	if _, st := h.tryLogin("kiddo", accountUserPassword); st != http.StatusOK {
		t.Fatalf("kid password must be unchanged after the refused call, login got %d", st)
	}

	if st, body := change(h.member, "wrong-current", "MemberNewPass1!"); st != http.StatusForbidden {
		t.Fatalf("member with wrong current password: expected 403, got %d %s", st, body)
	}
	if st, body := change(h.member, accountUserPassword, "short"); st != http.StatusBadRequest {
		t.Fatalf("member with short new password: expected 400, got %d %s", st, body)
	}
	memberTablet := h.login("viewer", accountUserPassword)
	if st, body := change(h.member, accountUserPassword, "MemberNewPass1!"); st != http.StatusOK || !strings.Contains(body, `"other_sessions_signed_out":1`) {
		t.Fatalf("member: expected 200 with one other session signed out, got %d %s", st, body)
	}
	if !h.signedIn(h.member) {
		t.Fatalf("the member's current session must stay signed in")
	}
	if h.signedIn(memberTablet) {
		t.Fatalf("the member's other session must be signed out")
	}
	if _, st := h.tryLogin("viewer", accountUserPassword); st != http.StatusUnauthorized {
		t.Fatalf("member's old password still signs in: %d", st)
	}
	h.login("viewer", "MemberNewPass1!")

	if st, body := change(h.owner, accountOwnerPassword, "OwnerNewPassword2!"); st != http.StatusOK {
		t.Fatalf("owner: expected 200, got %d %s", st, body)
	}
	h.login("admin", "OwnerNewPassword2!")
	if !h.signedIn(h.member) {
		t.Fatalf("an owner's password change must not sign out other users")
	}
}

func TestPasswordChangeIsRefusedForAPIKeys(t *testing.T) {
	h := newAccountHousehold(t)
	st, body := h.do(h.owner, "POST", "/api/v1/auth/api-keys", `{"name":"automation","scopes":["admin"]}`)
	if st != http.StatusCreated && st != http.StatusOK {
		t.Fatalf("create api key: %d %s", st, body)
	}
	start := strings.Index(body, "vbr_")
	if start < 0 {
		t.Fatalf("api key missing in %s", body)
	}
	key := body[start:]
	key = key[:strings.IndexAny(key, `"`)]

	for _, path := range []string{"/api/v1/auth/password", "/api/v1/auth/sessions/revoke-others"} {
		req, _ := http.NewRequest("POST", h.base+path, strings.NewReader(fmt.Sprintf(`{"current_password":%q,"new_password":"ViaApiKeyPass1!"}`, accountOwnerPassword)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Api-Key", key)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("%s with an API key: expected 403, got %d", path, resp.StatusCode)
		}
	}
	h.login("admin", accountOwnerPassword)
}

func TestRepeatedWrongCurrentPasswordIsThrottled(t *testing.T) {
	h := newAccountHousehold(t)
	throttled := false
	for i := 0; i < 30; i++ {
		st, _ := h.do(h.member, "POST", "/api/v1/auth/password", `{"current_password":"guess-guess","new_password":"GuessedPass123!"}`)
		if st == http.StatusTooManyRequests {
			throttled = true
			break
		}
		if st != http.StatusForbidden {
			t.Fatalf("attempt %d: expected 403 or 429, got %d", i, st)
		}
	}
	if !throttled {
		t.Fatalf("30 wrong guesses of the current password were never throttled")
	}
}

func TestSignOutOtherSessionsByRole(t *testing.T) {
	h := newAccountHousehold(t)
	if st, _ := h.do(nil, "POST", "/api/v1/auth/sessions/revoke-others", ""); st != http.StatusUnauthorized {
		t.Fatalf("anonymous: expected 401, got %d", st)
	}
	for name, c := range map[string]*http.Cookie{"admin": h.owner, "viewer": h.member, "kiddo": h.kid} {
		password := accountUserPassword
		if name == "admin" {
			password = accountOwnerPassword
		}
		other := h.login(name, password)
		st, body := h.do(c, "POST", "/api/v1/auth/sessions/revoke-others", "")
		if st != http.StatusOK || !strings.Contains(body, `"signed_out":1`) {
			t.Fatalf("%s: expected 200 with one session signed out, got %d %s", name, st, body)
		}
		if !h.signedIn(c) || h.signedIn(other) {
			t.Fatalf("%s: caller must stay signed in and the other session must be signed out", name)
		}
	}
	if !h.signedIn(h.owner) || !h.signedIn(h.member) || !h.signedIn(h.kid) {
		t.Fatalf("signing out one user's other sessions touched a different user")
	}
}

func TestOwnerSetsHouseholdPasswordByRole(t *testing.T) {
	h := newAccountHousehold(t)
	path := fmt.Sprintf("/api/v1/users/%d/password", h.ids["kiddo"])
	body := `{"new_password":"ParentChosenPass1!"}`

	if st, _ := h.do(nil, "POST", path, body); st != http.StatusUnauthorized {
		t.Fatalf("anonymous: expected 401, got %d", st)
	}
	for name, c := range map[string]*http.Cookie{"member": h.member, "kid": h.kid} {
		if st, b := h.do(c, "POST", path, body); st != http.StatusForbidden {
			t.Fatalf("%s: expected 403, got %d %s", name, st, b)
		}
	}
	if st, b := h.do(h.owner, "POST", path, `{"new_password":"tiny"}`); st != http.StatusBadRequest {
		t.Fatalf("owner with short password: expected 400, got %d %s", st, b)
	}
	if st, b := h.do(h.owner, "POST", "/api/v1/users/999999/password", body); st != http.StatusNotFound {
		t.Fatalf("unknown user: expected 404, got %d %s", st, b)
	}
	if st, b := h.do(h.owner, "POST", "/api/v1/users/1/password", body); st != http.StatusForbidden {
		t.Fatalf("owner account through the household route: expected 403, got %d %s", st, b)
	}
	if st, b := h.do(h.owner, "POST", path, body); st != http.StatusOK {
		t.Fatalf("owner: expected 200, got %d %s", st, b)
	}
	if h.signedIn(h.kid) {
		t.Fatalf("the kid's sessions must be signed out after the owner sets a new password")
	}
	if _, st := h.tryLogin("kiddo", accountUserPassword); st != http.StatusUnauthorized {
		t.Fatalf("kid's old password still signs in: %d", st)
	}
	h.login("kiddo", "ParentChosenPass1!")
}

func TestUserUpdateRefusesFieldsItDoesNotChange(t *testing.T) {
	h := newAccountHousehold(t)
	path := fmt.Sprintf("/api/v1/users/%d", h.ids["viewer"])

	st, body := h.do(h.owner, "PATCH", path, `{"password":"SneakedInPass1!"}`)
	if st != http.StatusBadRequest || !strings.Contains(body, "/password") {
		t.Fatalf("a password in a user update must be refused and point at the password route, got %d %s", st, body)
	}
	if _, st := h.tryLogin("viewer", "SneakedInPass1!"); st == http.StatusOK {
		t.Fatal("the refused update must not have changed the password")
	}
	if c, _ := h.tryLogin("viewer", accountUserPassword); c == nil {
		t.Fatal("the original password must still work after the refused update")
	}
	if st, body := h.do(h.owner, "PATCH", path, `{"auto_approve":true,"nickname":"x"}`); st != http.StatusBadRequest || !strings.Contains(body, "nickname") {
		t.Fatalf("an unknown field must be refused by name, got %d %s", st, body)
	}
	if st, body := h.do(h.owner, "PATCH", path, `{"auto_approve":true}`); st != http.StatusOK {
		t.Fatalf("a supported field must still update, got %d %s", st, body)
	}
	member := h.login("viewer", accountUserPassword)
	if st, _ := h.do(member, "PATCH", path, `{"auto_approve":true}`); st != http.StatusForbidden {
		t.Fatalf("a member must not update users, got %d", st)
	}
	if st, _ := h.do(nil, "PATCH", path, `{"auto_approve":true}`); st != http.StatusUnauthorized {
		t.Fatalf("anonymous must not update users, got %d", st)
	}
}
