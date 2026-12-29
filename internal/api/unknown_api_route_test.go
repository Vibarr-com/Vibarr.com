package api_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// An API path that does not exist answers 404 and a known path asked with the wrong method answers
// 405, both as JSON. Neither may fall through to the app shell (200 text/html), with or without a
// Base URL, and whatever the caller's sign-in state.
func TestUnknownAPIPathsAndWrongMethodsAnswerJSONErrors(t *testing.T) {
	srv, _, _, ownerC, _, _, _ := setupMCPRBACServer(t)
	h := srv.Handler()

	check := func(prefix string) {
		t.Helper()
		cases := []struct {
			method, path string
			cookie       *http.Cookie
			want         int
			allow        string
		}{
			{http.MethodGet, "/api/v1/does-not-exist", nil, http.StatusNotFound, ""},
			{http.MethodGet, "/api/v1/does-not-exist", ownerC, http.StatusNotFound, ""},
			{http.MethodPost, "/api/v2/anything", nil, http.StatusNotFound, ""},
			{http.MethodGet, "/api/", nil, http.StatusNotFound, ""},
			{http.MethodGet, "/api/v1/users/1/unknown-child", ownerC, http.StatusNotFound, ""},
			{http.MethodPost, "/api/v1/health", nil, http.StatusMethodNotAllowed, "GET"},
			{http.MethodDelete, "/api/v1/settings", ownerC, http.StatusMethodNotAllowed, "GET, PATCH"},
			{http.MethodGet, "/api/v1/auth/login", nil, http.StatusMethodNotAllowed, "POST"},
			{http.MethodPut, "/api/v1/users/7", nil, http.StatusMethodNotAllowed, "PATCH, DELETE"},
		}
		for _, c := range cases {
			rec := doAs(h, c.method, prefix+c.path, "", "", c.cookie, nil)
			label := c.method + " " + prefix + c.path
			if rec.Code != c.want {
				t.Errorf("%s: status %d, want %d", label, rec.Code, c.want)
			}
			if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
				t.Errorf("%s: Content-Type %q, want JSON", label, ct)
			}
			var body struct {
				Detail string `json:"detail"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Detail == "" {
				t.Errorf("%s: body %q is not a JSON error", label, rec.Body.String())
			}
			if got := rec.Header().Get("Allow"); got != c.allow {
				t.Errorf("%s: Allow %q, want %q", label, got, c.allow)
			}
		}
		// Client-side routes of the app itself still get the shell.
		if rec := doAs(h, http.MethodGet, prefix+"/library/movies", "", "", nil, nil); rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Content-Type"), "text/html") {
			t.Errorf("GET %s/library/movies: %d %q, want the app shell", prefix, rec.Code, rec.Header().Get("Content-Type"))
		}
	}

	check("")
	if rec := doAs(h, http.MethodPatch, "/api/v1/system/hosting", `{"base_url":"/vibarr"}`, "", ownerC, nil); rec.Code != http.StatusOK {
		t.Fatalf("set base url: %d", rec.Code)
	}
	check("/vibarr")
}

// The app shell is only ever read. Writing to a page path is refused instead of answered with HTML.
func TestAppShellRefusesNonReadMethods(t *testing.T) {
	srv, _, _, _, _, _, _ := setupMCPRBACServer(t)
	h := srv.Handler()
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		for _, path := range []string{"/", "/ping", "/library/movies"} {
			rec := doAs(h, method, path, "", "", nil, nil)
			if rec.Code != http.StatusMethodNotAllowed {
				t.Errorf("%s %s: status %d, want 405", method, path, rec.Code)
			}
			if strings.Contains(rec.Body.String(), "<html") {
				t.Errorf("%s %s: answered with the app shell", method, path)
			}
		}
	}
	if rec := doAs(h, http.MethodHead, "/", "", "", nil, nil); rec.Code != http.StatusOK {
		t.Errorf("HEAD /: status %d, want 200", rec.Code)
	}
}
