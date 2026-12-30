package config

import "testing"

func TestLoadParsesCookieSecureBoolAndRejectsInvalidEnv(t *testing.T) {
	dir := t.TempDir()

	// "1" is standard boolean env syntax and must enable CookieSecure.
	t.Setenv("VIBARR_COOKIE_SECURE", "1")
	t.Setenv("VIBARR_SESSION_TTL_HOURS", "")
	t.Setenv("VIBARR_PORT", "")
	cfg, err := Load("", 0, dir)
	if err != nil {
		t.Fatalf("Load(VIBARR_COOKIE_SECURE=1): %v", err)
	}
	if !cfg.CookieSecure {
		t.Fatalf("expected CookieSecure=true for VIBARR_COOKIE_SECURE=1")
	}

	// Malformed VIBARR_COOKIE_SECURE must fail startup instead of silently turning off secure cookies.
	t.Setenv("VIBARR_COOKIE_SECURE", "definitely")
	if _, err := Load("", 0, dir); err == nil {
		t.Fatalf("expected error for invalid VIBARR_COOKIE_SECURE, got nil")
	}

	// Malformed VIBARR_SESSION_TTL_HOURS must fail startup instead of silently falling back.
	t.Setenv("VIBARR_COOKIE_SECURE", "true")
	for _, bad := range []string{"24h", "0", "-10", "99999"} {
		t.Setenv("VIBARR_SESSION_TTL_HOURS", bad)
		if _, err := Load("", 0, dir); err == nil {
			t.Fatalf("expected error for VIBARR_SESSION_TTL_HOURS=%q, got nil", bad)
		}
	}

	// Valid VIBARR_SESSION_TTL_HOURS succeeds.
	t.Setenv("VIBARR_SESSION_TTL_HOURS", "72")
	cfg, err = Load("", 0, dir)
	if err != nil {
		t.Fatalf("Load(VIBARR_SESSION_TTL_HOURS=72): %v", err)
	}
	if cfg.SessionTTLHours != 72 {
		t.Fatalf("SessionTTLHours = %d, want 72", cfg.SessionTTLHours)
	}
}
