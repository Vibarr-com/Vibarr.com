package api

import (
	"net/http/httptest"
	"testing"
)

// A proxy may add its own X-Forwarded-For line instead of extending the one the visitor sent.
// The visitor's own line must not decide which address Vibarr sees.
func TestForwardedAddressUsesEveryHeaderLine(t *testing.T) {
	h := newHostingState("", "")
	if err := h.apply(HostingConfig{TrustedProxies: []string{"10.0.0.2/32"}}); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/api/v1/status", nil)
	req.RemoteAddr = "10.0.0.2:44321"
	req.Header.Add("X-Forwarded-For", "127.0.0.1")   // sent by the visitor
	req.Header.Add("X-Forwarded-For", "203.0.113.9") // added by the trusted proxy
	if got := h.clientIP(req).String(); got != "203.0.113.9" {
		t.Fatalf("visitor address = %s, want the one the trusted proxy added (203.0.113.9)", got)
	}

	single := httptest.NewRequest("GET", "/api/v1/status", nil)
	single.RemoteAddr = "10.0.0.2:44321"
	single.Header.Set("X-Forwarded-For", "127.0.0.1, 203.0.113.9")
	if got := h.clientIP(single).String(); got != "203.0.113.9" {
		t.Fatalf("visitor address = %s, want 203.0.113.9", got)
	}
}
