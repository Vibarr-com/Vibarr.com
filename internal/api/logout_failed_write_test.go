package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
)

func signedInToken(t *testing.T, authSvc *auth.Service, username string) string {
	t.Helper()
	ctx := context.Background()
	u, err := authSvc.LookupActiveUserByUsername(ctx, username)
	if err != nil {
		t.Fatal(err)
	}
	token, err := authSvc.CreateSession(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

// A sign-out that could not be saved must not look like one that worked: the app sends it again
// only when it is told about the failure, and it needs the cookie to do so.
func TestLogoutReportsASessionItCouldNotEnd(t *testing.T) {
	srv, authSvc := newHouseholdBypassServer(t)
	srv.setAuthMode("login")
	h := srv.Handler()
	token := signedInToken(t, authSvc, "member1")
	cookie := &http.Cookie{Name: auth.SessionCookieName, Value: token}

	if _, err := srv.db.Main.Exec("CREATE TRIGGER session_delete_fails BEFORE DELETE ON sessions BEGIN SELECT RAISE(ABORT, 'simulated write failure'); END"); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, lanRequest(http.MethodPost, "/api/v1/auth/logout", "", cookie))
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("logout with a failing write = %d %s, want 500", rec.Code, rec.Body.String())
	}
	if c := cookieNamed(rec, auth.SessionCookieName); c != nil {
		t.Errorf("the cookie was cleared while its session is still open: %+v", c)
	}

	if _, err := srv.db.Main.Exec("DROP TRIGGER session_delete_fails"); err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, lanRequest(http.MethodPost, "/api/v1/auth/logout", "", cookie))
	if rec.Code != http.StatusOK {
		t.Fatalf("second logout = %d %s, want 200", rec.Code, rec.Body.String())
	}
	if c := cookieNamed(rec, auth.SessionCookieName); c == nil || c.MaxAge >= 0 {
		t.Errorf("the cookie was not cleared after signing out: %+v", c)
	}
	if _, err := authSvc.VerifySession(context.Background(), token); err == nil {
		t.Error("the session still works after signing out")
	}
}

// Closing the tab right after signing out, or right after signing in again, still ends the session.
func TestSessionEndsWhenTheBrowserLeavesEarly(t *testing.T) {
	srv, authSvc := newHouseholdBypassServer(t)
	for name, end := range map[string]func(*http.Request){
		"sign out":      func(r *http.Request) { srv.handleAuthLogout(httptest.NewRecorder(), r) },
		"sign in again": srv.endReplacedSession,
	} {
		t.Run(name, func(t *testing.T) {
			token := signedInToken(t, authSvc, "member1")
			req := lanRequest(http.MethodPost, "/api/v1/auth/logout", "", &http.Cookie{Name: auth.SessionCookieName, Value: token})
			gone, cancel := context.WithCancel(req.Context())
			cancel()
			end(req.WithContext(gone))
			if _, err := authSvc.VerifySession(context.Background(), token); err == nil {
				t.Error("the session still works")
			}
		})
	}
}
