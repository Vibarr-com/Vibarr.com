package api

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMultiHopForwardedProtoAndSnippetSanitization_Cycle117(t *testing.T) {
	hs := newHostingState("", "")
	cfg := DefaultHostingConfig()
	cfg.TrustedProxies = []string{"127.0.0.1/32", "172.18.0.0/16"}
	if err := hs.apply(cfg); err != nil {
		t.Fatal(err)
	}

	// 1. Multi-hop X-Forwarded-Proto ("https, http") from trusted proxy enables Secure cookie.
	rMulti := httptest.NewRequest("GET", "/api/v1/health", nil)
	rMulti.RemoteAddr = "172.18.0.4:44321"
	rMulti.Header.Set("X-Forwarded-Proto", "https, http")
	if !hs.shouldUseSecureCookie(rMulti, false) {
		t.Fatal("expected multi-hop X-Forwarded-Proto 'https, http' to enable Secure cookie")
	}

	// 2. RFC 7239 Forwarded header (proto=https) from trusted proxy enables Secure cookie.
	rFwd := httptest.NewRequest("GET", "/api/v1/health", nil)
	rFwd.RemoteAddr = "172.18.0.4:44321"
	rFwd.Header.Set("Forwarded", `for=203.0.113.9;proto="https";host=vibarr.example.com`)
	if !hs.shouldUseSecureCookie(rFwd, false) {
		t.Fatal("expected RFC 7239 Forwarded proto=https to enable Secure cookie")
	}

	// 3. X-Forwarded-Ssl: on from trusted proxy enables Secure cookie.
	rSSL := httptest.NewRequest("GET", "/api/v1/health", nil)
	rSSL.RemoteAddr = "127.0.0.1:44321"
	rSSL.Header.Set("X-Forwarded-Ssl", "on")
	if !hs.shouldUseSecureCookie(rSSL, false) {
		t.Fatal("expected X-Forwarded-Ssl: on from trusted proxy to enable Secure cookie")
	}

	// 4. Untrusted peer spoofing Forwarded / X-Forwarded-Ssl / multi-hop XFP must still be ignored!
	rSpoof := httptest.NewRequest("GET", "/api/v1/health", nil)
	rSpoof.RemoteAddr = "198.51.100.99:55555"
	rSpoof.Header.Set("X-Forwarded-Proto", "https, http")
	rSpoof.Header.Set("Forwarded", "for=1.2.3.4;proto=https")
	rSpoof.Header.Set("X-Forwarded-Ssl", "on")
	if hs.shouldUseSecureCookie(rSpoof, false) {
		t.Fatal("untrusted peer must never trigger Secure cookie detection")
	}

	// 5. GenerateProxySnippet sanitizes malicious newlines/semicolons/backticks in hostDomain.
	_, nginxCfg := GenerateProxySnippet("nginx", cfg, "https://media.example.com/path\n    return 200 evil;", 9705)
	if strings.Contains(nginxCfg, "return 200 evil") || !strings.Contains(nginxCfg, "server_name media.example.com;") {
		t.Fatalf("nginx snippet failed domain sanitization:\n%s", nginxCfg)
	}
	_, traefikCfg := GenerateProxySnippet("traefik", cfg, "media.example.com`) || PathPrefix(`/", 9705)
	if strings.Contains(traefikCfg, "PathPrefix(`/") || !strings.Contains(traefikCfg, "Host(`media.example.com`)") {
		t.Fatalf("traefik snippet failed domain sanitization:\n%s", traefikCfg)
	}
}
