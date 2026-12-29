package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
)

// Someone who is the owner only because they are on the home network must not leave behind an
// account that also works from outside.
func TestLocalBypassCannotCreateOrChangeAccounts(t *testing.T) {
	srv, authSvc := newHouseholdBypassServer(t)
	h := srv.Handler()
	ctx := context.Background()
	member, err := authSvc.LookupActiveUserByUsername(ctx, "member1")
	if err != nil {
		t.Fatal(err)
	}
	off := true
	if err := authSvc.UpdateHouseholdUser(ctx, member.ID, auth.UpdateUserInput{Disabled: &off}); err != nil {
		t.Fatal(err)
	}
	memberPath := fmt.Sprintf("/api/v1/users/%d", member.ID)
	call := func(method, path, body string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, lanRequest(method, path, body, cookies...))
		return rec
	}

	const newMember = `{"username":"friend","password":"FriendPass123!","role":"member"}`
	if rec := call(http.MethodPost, "/api/v1/users", newMember); rec.Code != http.StatusForbidden {
		t.Errorf("create member through local bypass = %d %s, want 403", rec.Code, rec.Body.String())
	}
	if rec := call(http.MethodPatch, memberPath, `{"disabled":false}`); rec.Code != http.StatusForbidden {
		t.Errorf("enable member through local bypass = %d %s, want 403", rec.Code, rec.Body.String())
	}
	if _, err := authSvc.LookupActiveUserByUsername(ctx, "member1"); err == nil {
		t.Error("the turned-off account works again")
	}
	if t.Failed() {
		return
	}

	// The owner signed in with a password on the same network keeps both.
	login := call(http.MethodPost, "/api/v1/auth/login", `{"username":"owner1","password":"StrongPass123!"}`)
	session := cookieNamed(login, auth.SessionCookieName)
	if session == nil {
		t.Fatalf("owner login = %d %s", login.Code, login.Body.String())
	}
	if rec := call(http.MethodPost, "/api/v1/users", newMember, session); rec.Code != http.StatusCreated {
		t.Errorf("create member as the signed-in owner = %d %s, want 201", rec.Code, rec.Body.String())
	}
	if rec := call(http.MethodPatch, memberPath, `{"disabled":false}`, session); rec.Code != http.StatusOK {
		t.Errorf("enable member as the signed-in owner = %d %s, want 200", rec.Code, rec.Body.String())
	}
}

func TestLocalBypassCannotSetPasswordsOrInvite(t *testing.T) {
	srv, authSvc := newHouseholdBypassServer(t)
	h := srv.Handler()
	member, err := authSvc.LookupActiveUserByUsername(context.Background(), "member1")
	if err != nil {
		t.Fatal(err)
	}
	memberPath := fmt.Sprintf("/api/v1/users/%d", member.ID)
	call := func(method, path, body string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, lanRequest(method, path, body, cookies...))
		return rec
	}
	const newPassword, invite = `{"new_password":"TakenOver123!"}`, `{"role":"member"}`

	if rec := call(http.MethodPost, memberPath+"/password", newPassword); rec.Code != http.StatusForbidden {
		t.Errorf("set a member's password through local bypass = %d %s, want 403", rec.Code, rec.Body.String())
	}
	if rec := call(http.MethodPost, "/api/v1/users/invites", invite); rec.Code != http.StatusForbidden {
		t.Errorf("create an invite through local bypass = %d %s, want 403", rec.Code, rec.Body.String())
	}
	if rec := call(http.MethodPost, "/api/v1/auth/login", `{"username":"member1","password":"MemberPass123!"}`); rec.Code != http.StatusOK {
		t.Errorf("the member's own password no longer works: %d", rec.Code)
	}

	login := call(http.MethodPost, "/api/v1/auth/login", `{"username":"owner1","password":"StrongPass123!"}`)
	session := cookieNamed(login, auth.SessionCookieName)
	if session == nil {
		t.Fatalf("owner login = %d %s", login.Code, login.Body.String())
	}
	if rec := call(http.MethodPost, memberPath+"/password", newPassword, session); rec.Code != http.StatusOK {
		t.Errorf("set a member's password as the signed-in owner = %d %s, want 200", rec.Code, rec.Body.String())
	}
	if rec := call(http.MethodPost, "/api/v1/users/invites", invite, session); rec.Code != http.StatusCreated {
		t.Errorf("create an invite as the signed-in owner = %d %s, want 201", rec.Code, rec.Body.String())
	}
}
