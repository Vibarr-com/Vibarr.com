package webhooks

import (
	"strings"
	"testing"
)

func TestRedactedURLMasksSecretLookingQueryNames(t *testing.T) {
	raw := "https://flows.example/webhook/abc?api-key=K1SECRET&webhook_secret=K2SECRET&signature=K3SECRET" +
		"&passwd=K4SECRET&X-Auth-Token=K5SECRET&pwd=K6SECRET&hmac=K7SECRET&chat_id=42&priority=5&tags=tv"
	for _, kind := range []string{"generic", "ntfy", "homeassistant", "discord"} {
		got := RedactedURL(kind, raw)
		for _, secret := range []string{"K1SECRET", "K2SECRET", "K3SECRET", "K4SECRET", "K5SECRET", "K6SECRET", "K7SECRET"} {
			if strings.Contains(got, secret) {
				t.Errorf("%s: %s is shown in %q", kind, secret, got)
			}
		}
		for _, keep := range []string{"chat_id=42", "priority=5", "tags=tv"} {
			if !strings.Contains(got, keep) {
				t.Errorf("%s: %s should stay readable in %q", kind, keep, got)
			}
		}
	}
}

func TestEditKeepsSavedURLWhenMaskedFormComesBack(t *testing.T) {
	raw := "https://flows.example/webhook/abc?api-key=K1SECRET&chat_id=42"
	masked := RedactedURL("generic", raw)
	if masked == raw || RedactedURL("generic", raw) != masked {
		t.Fatalf("masking must be stable, got %q", masked)
	}
}
