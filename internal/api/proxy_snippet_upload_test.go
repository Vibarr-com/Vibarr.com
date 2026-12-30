package api

import (
	"strings"
	"testing"
)

// nginx refuses any request body over 1 MB unless told otherwise, which would stop a backup
// restore through the proxy. The generated config lifts that limit and streams uploads through.
func TestNginxSnippetAllowsLargeUploads(t *testing.T) {
	for _, base := range []string{"", "/vibarr"} {
		_, content := GenerateProxySnippet("nginx", HostingConfig{BaseURL: base}, "media.example.com", 9705)
		for _, want := range []string{"client_max_body_size 0;", "proxy_request_buffering off;"} {
			if !strings.Contains(content, want) {
				t.Errorf("base %q: nginx snippet lacks %q:\n%s", base, want, content)
			}
		}
	}
}

// nginx refuses to load a "listen ... ssl" server that names no certificate, so the generated
// config carries the two certificate lines for the owner to point at their files.
func TestNginxSnippetNamesItsCertificate(t *testing.T) {
	_, content := GenerateProxySnippet("nginx", HostingConfig{}, "media.example.com", 9705)
	for _, want := range []string{
		"ssl_certificate     /etc/letsencrypt/live/media.example.com/fullchain.pem;",
		"ssl_certificate_key /etc/letsencrypt/live/media.example.com/privkey.pem;",
	} {
		if !strings.Contains(content, want) {
			t.Errorf("nginx snippet lacks %q:\n%s", want, content)
		}
	}
	// A port typed with the domain stays out of the certificate file path.
	_, content = GenerateProxySnippet("nginx", HostingConfig{}, "media.example.com:8443", 9705)
	if strings.Contains(content, "live/media.example.com:8443/") {
		t.Errorf("certificate path keeps the port:\n%s", content)
	}
}
