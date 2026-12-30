package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
)

func newCrossSiteServer(t *testing.T) (*Server, http.Handler, string) {
	t.Helper()
	cfg := &config.Config{Host: "127.0.0.1", Port: 9705, ConfigDir: t.TempDir()}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	authSvc := auth.NewService(dbm, 168)
	srv := NewServer(cfg, dbm, authSvc, events.NewBus(dbm), jobs.NewQueue(dbm))
	owner, err := authSvc.CreateOwner(context.Background(), "owner", "ownerpass123")
	if err != nil {
		t.Fatal(err)
	}
	tok, err := authSvc.CreateSession(context.Background(), owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	return srv, srv.Handler(), tok
}

func sampleRoutePath(pattern string) (method, path string) {
	method, path, _ = strings.Cut(pattern, " ")
	for k, v := range map[string]string{"{hash}": strings.Repeat("ab", 20), "{segment}": "seg0.ts", "{mediaType}": "movie", "{prefix}": "deadbeef", "{name}": "missing.vbk"} {
		path = strings.ReplaceAll(path, k, v)
	}
	for strings.Contains(path, "{") {
		i := strings.Index(path, "{")
		j := strings.Index(path[i:], "}")
		path = path[:i] + "1" + path[i+j+1:]
	}
	return method, path
}

func serveBriefly(h http.Handler, req *http.Request) *httptest.ResponseRecorder {
	ctx, cancel := context.WithTimeout(req.Context(), 2*time.Second)
	defer cancel()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req.WithContext(ctx))
	return rec
}

// A page on another site whose name is made to resolve to this server shares the browser's
// network position, so no sign-in mode that trusts the network may answer under that name.
func TestReboundHostIsNeverSignedInOnAnyRoute(t *testing.T) {
	srv, h, _ := newCrossSiteServer(t)
	for _, mode := range []string{"local_bypass", "no_auth", "proxy_auth"} {
		srv.setAuthMode(mode)
		good := httptest.NewRequest(http.MethodGet, "http://192.168.1.10:9705/api/v1/auth/me", nil)
		good.RemoteAddr = "192.168.1.20:51234"
		if mode == "proxy_auth" {
			good = httptest.NewRequest(http.MethodGet, "http://vibarr.local/api/v1/auth/me", nil)
			good.RemoteAddr = "127.0.0.1:51234"
			good.Header.Set("Remote-User", "owner")
		}
		if rec := serveBriefly(h, good); rec.Code != http.StatusOK {
			t.Fatalf("%s: own address = %d %s, want the network sign-in to work", mode, rec.Code, rec.Body.String())
		}
		for _, rt := range srv.Routes() {
			if rt.Access != AccessOwner && rt.Access != AccessUser {
				continue
			}
			method, path := sampleRoutePath(rt.Pattern)
			for _, peer := range []string{"192.168.1.20:51234", "127.0.0.1:51234"} {
				req := httptest.NewRequest(method, "http://rebind.evil.test:9705"+path, strings.NewReader("{}"))
				req.RemoteAddr = peer
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Origin", "http://rebind.evil.test:9705")
				req.Header.Set("Remote-User", "owner")
				if rec := serveBriefly(h, req); rec.Code != http.StatusUnauthorized {
					t.Errorf("%s: %s from %s under another site's name = %d, want 401", mode, rt.Pattern, peer, rec.Code)
				}
			}
		}
	}
}

// Every route that changes something refuses a browser request sent by another site, whatever
// the sign-in mode and even with the owner's session attached.
func TestCrossSiteWritesAreRefusedOnEveryRoute(t *testing.T) {
	srv, h, ownerSession := newCrossSiteServer(t)
	marks := []struct{ name, header, value string }{
		{"another origin", "Origin", "http://evil.test"},
		{"opaque origin", "Origin", "null"},
		{"cross-site fetch", "Sec-Fetch-Site", "cross-site"},
		{"same-site fetch", "Sec-Fetch-Site", "same-site"},
	}
	for _, mode := range []string{"login", "local_bypass", "no_auth", "proxy_auth"} {
		srv.setAuthMode(mode)
		for _, rt := range srv.Routes() {
			method, path := sampleRoutePath(rt.Pattern)
			if method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions {
				continue
			}
			for _, mk := range marks {
				req := httptest.NewRequest(method, "http://192.168.1.10:9705"+path, strings.NewReader("{}"))
				req.RemoteAddr = "192.168.1.20:51234"
				req.Header.Set("Content-Type", "text/plain")
				req.Header.Set(mk.header, mk.value)
				req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: ownerSession})
				if rec := serveBriefly(h, req); rec.Code != http.StatusForbidden {
					t.Errorf("%s: %s with %s = %d, want 403", mode, rt.Pattern, mk.name, rec.Code)
				}
			}
		}
	}
}
