package api

import (
	"strings"
	"testing"
)

// The Traefik config removes the sign-in headers a visitor sends, and the tunnel config,
// which cannot remove them, says so.
func TestProxySnippetsGuardSignInHeaders(t *testing.T) {
	for _, base := range []string{"", "/vibarr"} {
		_, out := GenerateProxySnippet("traefik", HostingConfig{BaseURL: base}, "media.example.com", 0)
		for _, want := range []string{
			`middlewares: ["vibarr-strip-sign-in"]`,
			"    vibarr-strip-sign-in:\n      headers:\n        customRequestHeaders:\n",
			`          Remote-User: ""`,
			`          X-Authentik-Username: ""`,
			`          X-Forwarded-User: ""`,
		} {
			if !strings.Contains(out, want) {
				t.Errorf("traefik, base %q: config lacks %q:\n%s", base, want, out)
			}
		}
	}
	_, out := GenerateProxySnippet("cloudflare", HostingConfig{}, "media.example.com", 0)
	if !strings.Contains(out, "# Keep Reverse Proxy SSO off") {
		t.Errorf("tunnel config does not warn about Reverse Proxy SSO:\n%s", out)
	}
}
