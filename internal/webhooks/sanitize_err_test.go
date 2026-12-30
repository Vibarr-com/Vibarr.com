package webhooks

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSanitizeErrKeepsMultibyteTextWhole(t *testing.T) {
	msg := strings.Repeat("a", maxSanitizedErrLen-4) + strings.Repeat("é", 20)
	got := sanitizeErr(errors.New(msg))
	if !utf8.ValidString(got) {
		t.Fatalf("cut inside a character: %q", got[len(got)-8:])
	}
	if len(got) > maxSanitizedErrLen {
		t.Fatalf("length %d is over %d", len(got), maxSanitizedErrLen)
	}
}
