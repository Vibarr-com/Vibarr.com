package diagnostics_test

import (
	"context"
	"testing"

	"github.com/vibarr/vibarr/internal/diagnostics"
	"github.com/vibarr/vibarr/internal/logring"
)

func TestSupportBundleHidesWhoDidWhatInLogFields(t *testing.T) {
	ring := logring.New(16)
	ring.Append("info", "auth", "sign-in ok", map[string]any{"user": "zed", "ip": "203.0.113.9", "user_id": 7})
	ring.Append("info", "auth", "invite sent", map[string]any{"username": "Al Q", "email": "pat.q@example.net", "login": "pq"})
	ring.Append("warn", "mail", "could not deliver to kim.r@example.net, will retry", nil)

	zipBytes, _, err := diagnostics.BuildSupportBundle(context.Background(), nil, diagnostics.SupportBundleOptions{
		AppVersion:   "test",
		DoctorReport: &diagnostics.DoctorReport{},
		LogRing:      ring,
		LogDir:       t.TempDir(),
	})
	if err != nil {
		t.Fatalf("BuildSupportBundle: %v", err)
	}
	for _, leak := range []string{"zed", "203.0.113.9", "Al Q", "pat.q", "=pq", "kim.r"} {
		if err := diagnostics.VerifySupportBundleZip(zipBytes, []string{leak}); err != nil {
			t.Errorf("%v", err)
		}
	}
	for _, keep := range []string{"user_id=7", "sign-in ok", "will retry"} {
		if diagnostics.VerifySupportBundleZip(zipBytes, []string{keep}) == nil {
			t.Errorf("%q should stay readable", keep)
		}
	}
}
