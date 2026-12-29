package email

import (
	"errors"
	"testing"
)

func TestSanitizeErrorKeepsSetupAndAddressProblems(t *testing.T) {
	for _, msg := range []string{
		"SMTP host and From address must be configured",
		"recipient: invalid email address",
		"from_address: email address is required",
	} {
		if got := SanitizeError(errors.New(msg)); got != msg {
			t.Errorf("SanitizeError(%q) = %q", msg, got)
		}
	}
	if got := SanitizeError(errors.New("dial tcp 10.1.2.3:587: i/o error")); got == "dial tcp 10.1.2.3:587: i/o error" {
		t.Fatalf("network detail leaked: %q", got)
	}
}
