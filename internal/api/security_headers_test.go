package api_test

import (
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"regexp"
	"strings"
	"testing"
)

// Every response carries the baseline browser hardening headers, and the HTML shell carries a
// Content-Security-Policy that only allows the bundled scripts.
func TestBrowserHardeningHeadersOnAPIAndAppShell(t *testing.T) {
	srv, _, _, _, _, _, _ := setupMCPRBACServer(t)
	h := srv.Handler()
	for _, path := range []string{"/", "/api/v1/health", "/api/v1/settings", "/library/movies", "/assets/missing.js"} {
		rec := doAs(h, http.MethodGet, path, "", "", nil, nil)
		if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("%s: X-Content-Type-Options = %q, want nosniff", path, got)
		}
		if got := rec.Header().Get("Referrer-Policy"); got != "same-origin" {
			t.Errorf("%s: Referrer-Policy = %q, want same-origin", path, got)
		}
	}
	for _, path := range []string{"/", "/library/movies"} {
		rec := doAs(h, http.MethodGet, path, "", "", nil, nil)
		csp := rec.Header().Get("Content-Security-Policy")
		for _, want := range []string{"default-src 'self'", "script-src 'self';", "connect-src 'self'", "object-src 'none'", "base-uri 'self'", "form-action 'self'"} {
			if !strings.Contains(csp, want) {
				t.Errorf("%s: Content-Security-Policy %q is missing %q", path, csp, want)
			}
		}
		if strings.Contains(csp, "'unsafe-eval'") {
			t.Errorf("%s: Content-Security-Policy allows eval: %q", path, csp)
		}
	}
}

// With a Base URL configured the shell contains one inline script; the policy must allow exactly
// that script by hash instead of allowing inline script in general.
func TestAppShellPolicyAllowsOnlyTheBaseURLInlineScript(t *testing.T) {
	srv, _, _, ownerC, _, _, _ := setupMCPRBACServer(t)
	h := srv.Handler()
	if rec := doAs(h, http.MethodPatch, "/api/v1/system/hosting", `{"base_url":"/vibarr"}`, "", ownerC, nil); rec.Code != http.StatusOK {
		t.Fatalf("set base_url: %d %s", rec.Code, rec.Body.String())
	}
	rec := doAs(h, http.MethodGet, "/vibarr/", "", "", nil, nil)
	m := regexp.MustCompile(`<script>([^<]+)</script>`).FindStringSubmatch(rec.Body.String())
	if m == nil {
		t.Fatalf("no inline Base URL script in the shell: %s", rec.Body.String())
	}
	sum := sha256.Sum256([]byte(m[1]))
	want := "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
	csp := rec.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "script-src 'self' "+want+";") {
		t.Errorf("Content-Security-Policy %q does not allow the inline Base URL script %s", csp, want)
	}
	if strings.Contains(csp, "script-src 'self' 'unsafe-inline'") {
		t.Errorf("Content-Security-Policy allows any inline script: %q", csp)
	}
}

// Pages of another origin must not be able to put the UI in a frame and trick a signed-in user
// into clicking its controls.
func TestFramingByAnotherOriginIsRefused(t *testing.T) {
	srv, _, _, _, _, _, _ := setupMCPRBACServer(t)
	h := srv.Handler()
	for _, path := range []string{"/", "/library/movies", "/api/v1/health", "/api/v1/settings"} {
		rec := doAs(h, http.MethodGet, path, "", "", nil, nil)
		if got := rec.Header().Get("X-Frame-Options"); got != "SAMEORIGIN" {
			t.Errorf("%s: X-Frame-Options = %q, want SAMEORIGIN", path, got)
		}
	}
	rec := doAs(h, http.MethodGet, "/", "", "", nil, nil)
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors 'self'") {
		t.Errorf("Content-Security-Policy %q is missing frame-ancestors 'self'", csp)
	}
}
