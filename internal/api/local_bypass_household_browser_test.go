package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
)

func newHouseholdBypassServer(t *testing.T) (*Server, *auth.Service) {
	t.Helper()
	dir := t.TempDir()
	cfg, err := config.Load("127.0.0.1", 9705, dir)
	if err != nil {
		t.Fatal(err)
	}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	authSvc := auth.NewService(dbm, 168)
	srv := NewServer(cfg, dbm, authSvc, events.NewBus(dbm), jobs.NewQueue(dbm))
	ctx := context.Background()
	if _, err := authSvc.CreateOwner(ctx, "owner1", "StrongPass123!"); err != nil {
		t.Fatal(err)
	}
	for _, u := range []auth.CreateUserInput{
		{Username: "kiddo", Password: "KidPassword123!", Role: "kid"},
		{Username: "member1", Password: "MemberPass123!", Role: "member"},
	} {
		if _, err := authSvc.CreateHouseholdUser(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	srv.setAuthMode("local_bypass")
	return srv, authSvc
}

func lanRequest(method, path, body string, cookies ...*http.Cookie) *http.Request {
	var req *http.Request
	if body != "" {
		req = httptest.NewRequest(method, "http://127.0.0.1:9705"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	} else {
		req = httptest.NewRequest(method, "http://127.0.0.1:9705"+path, nil)
	}
	req.RemoteAddr = "192.168.1.50:41234"
	for _, c := range cookies {
		req.AddCookie(c)
	}
	return req
}

func statusUser(t *testing.T, h http.Handler, cookies ...*http.Cookie) (bool, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, lanRequest(http.MethodGet, "/api/v1/auth/status", "", cookies...))
	var out struct {
		Authenticated bool `json:"authenticated"`
		User          *struct {
			Role string `json:"role"`
		} `json:"user"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("status: %v %s", err, rec.Body.String())
	}
	role := ""
	if out.User != nil {
		role = out.User.Role
	}
	return out.Authenticated, role
}

func cookieNamed(rec *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

// A browser a kid or member signed in on must not turn into the owner on the home network once
// that session ends (sign-out, browser restart, revoked session). Other LAN browsers keep the bypass.
func TestLocalBypassNeverMakesAHouseholdBrowserTheOwner(t *testing.T) {
	for _, who := range []struct{ name, pass, role string }{
		{"kiddo", "KidPassword123!", "kid"},
		{"member1", "MemberPass123!", "member"},
	} {
		t.Run(who.role, func(t *testing.T) {
			srv, _ := newHouseholdBypassServer(t)
			h := srv.Handler()

			if ok, role := statusUser(t, h); !ok || role != "owner" {
				t.Fatalf("plain LAN browser: authenticated=%v role=%q, want the owner (bypass unchanged)", ok, role)
			}

			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, lanRequest(http.MethodPost, "/api/v1/auth/login", `{"username":"`+who.name+`","password":"`+who.pass+`"}`))
			if rec.Code != http.StatusOK {
				t.Fatalf("login = %d %s", rec.Code, rec.Body.String())
			}
			session := cookieNamed(rec, auth.SessionCookieName)
			marker := cookieNamed(rec, householdBrowserCookieName)
			if session == nil || marker == nil {
				t.Fatalf("login cookies: session=%v household marker=%v", session != nil, marker != nil)
			}
			if marker.MaxAge <= 0 || !marker.HttpOnly {
				t.Fatalf("household marker must be a lasting HttpOnly cookie: %+v", marker)
			}
			if ok, role := statusUser(t, h, session, marker); !ok || role != who.role {
				t.Fatalf("signed in: authenticated=%v role=%q", ok, role)
			}

			out := httptest.NewRecorder()
			h.ServeHTTP(out, lanRequest(http.MethodPost, "/api/v1/auth/logout", "", session, marker))
			if out.Code != http.StatusOK {
				t.Fatalf("logout = %d", out.Code)
			}
			if ok, role := statusUser(t, h, marker); ok {
				t.Fatalf("after sign-out the browser is %q on the LAN, want the sign-in page", role)
			}
			if ok, _ := statusUser(t, h, session, marker); ok {
				t.Fatal("a revoked session on a household browser fell back to the owner")
			}
			ownerReq := lanRequest(http.MethodGet, "/api/v1/settings", "", marker)
			ownerRec := httptest.NewRecorder()
			h.ServeHTTP(ownerRec, ownerReq)
			if ownerRec.Code != http.StatusUnauthorized {
				t.Fatalf("owner route from the household browser = %d, want 401", ownerRec.Code)
			}
		})
	}
}

func TestLocalBypassOwnerSignInDoesNotMarkTheBrowser(t *testing.T) {
	srv, _ := newHouseholdBypassServer(t)
	h := srv.Handler()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, lanRequest(http.MethodPost, "/api/v1/auth/login", `{"username":"owner1","password":"StrongPass123!"}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("login = %d %s", rec.Code, rec.Body.String())
	}
	if cookieNamed(rec, householdBrowserCookieName) != nil {
		t.Fatal("an owner sign-in must not take the LAN bypass away from that browser")
	}
}

// Sessions that already existed before this protection keep working and mark the browser on the
// next page load.
func TestLocalBypassExistingHouseholdSessionMarksTheBrowser(t *testing.T) {
	srv, authSvc := newHouseholdBypassServer(t)
	h := srv.Handler()
	kid, err := authSvc.LookupActiveUserByUsername(context.Background(), "kiddo")
	if err != nil {
		t.Fatal(err)
	}
	tok, err := authSvc.CreateSession(context.Background(), kid.ID)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, lanRequest(http.MethodGet, "/api/v1/auth/status", "", &http.Cookie{Name: auth.SessionCookieName, Value: tok}))
	if cookieNamed(rec, householdBrowserCookieName) == nil {
		t.Fatal("status for a signed-in kid did not mark the browser")
	}
}
