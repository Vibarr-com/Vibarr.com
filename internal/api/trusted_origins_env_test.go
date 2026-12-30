package api

import "testing"

func TestEnvTrustedOriginsKeepsValidEntriesWhenOneIsMalformed(t *testing.T) {
	hs := newHostingState("", "https://valid.example.com/, not-a-url, https://also-valid.example.com:8443")
	cfg := hs.getConfig()
	if len(cfg.TrustedOrigins) != 2 {
		t.Fatalf("expected 2 valid trusted origins kept, got %v", cfg.TrustedOrigins)
	}
	if cfg.TrustedOrigins[0] != "https://valid.example.com" || cfg.TrustedOrigins[1] != "https://also-valid.example.com:8443" {
		t.Fatalf("unexpected trusted origins: %v", cfg.TrustedOrigins)
	}
}
