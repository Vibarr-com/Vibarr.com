package api

import (
	"strings"
	"testing"
)

// Caddy runs forward_auth before request_header unless both sit in a route block, and
// header_up inside reverse_proxy would also delete the name the sign-in check just set.
func TestCaddySnippetKeepsForwardAuthName(t *testing.T) {
	for _, base := range []string{"", "/vibarr"} {
		_, content := GenerateProxySnippet("caddy", HostingConfig{BaseURL: base}, "media.example.com", 9705)
		if strings.Contains(content, "header_up -") {
			t.Fatalf("base %q: the sign-in header is deleted after forward_auth set it:\n%s", base, content)
		}
		last := -1
		for _, want := range []string{
			"route {",
			"request_header -Remote-User",
			"request_header -X-Authentik-Username",
			"request_header -X-Forwarded-User",
			"forward_auth",
			"reverse_proxy ",
			"flush_interval -1",
		} {
			at := strings.Index(content, want)
			if at <= last {
				t.Fatalf("base %q: %q is missing or out of order:\n%s", base, want, content)
			}
			last = at
		}
		if strings.Count(content, "{") != strings.Count(content, "}") {
			t.Fatalf("base %q: braces do not match:\n%s", base, content)
		}
	}
}

// The sign-in check sends visitors back to the address it was asked about, so on a subpath
// install it has to see that address before the subpath is taken off.
func TestCaddySnippetChecksSignInBeforeStrippingSubpath(t *testing.T) {
	_, content := GenerateProxySnippet("caddy", HostingConfig{BaseURL: "/vibarr"}, "media.example.com", 9705)
	auth := strings.Index(content, "forward_auth")
	strip := strings.Index(content, "uri strip_prefix /vibarr\n")
	upstream := strings.Index(content, "reverse_proxy ")
	if strings.Contains(content, "handle_path") || auth < 0 || strip < auth || upstream < strip {
		t.Fatalf("the subpath is taken off before the sign-in check:\n%s", content)
	}
}
