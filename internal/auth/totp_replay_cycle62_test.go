package auth

import (
	"encoding/base32"
	"testing"
	"time"
)

func TestAcceptTOTPRejectsReplayWithinWindow(t *testing.T) {
	key := []byte("12345678901234567890")
	secret := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(key)
	now := time.Unix(1_700_000_010, 0).UTC()
	step := now.Unix() / 30
	code := ComputeTOTP(key, step)

	s := &Service{}
	if !s.acceptTOTP(1, secret, code, now) {
		t.Fatal("first use of a valid code must be accepted")
	}
	if s.acceptTOTP(1, secret, code, now) {
		t.Fatal("replaying the same code must be rejected")
	}
	if s.acceptTOTP(1, secret, code, now.Add(25*time.Second)) {
		t.Fatal("replaying the code later in its skew window must be rejected")
	}
	// An older step (still inside ±1 skew) must not be accepted after a newer one was used.
	if s.acceptTOTP(1, secret, ComputeTOTP(key, step-1), now) {
		t.Fatal("a code from an older time-step must be rejected after a newer one was accepted")
	}
	// Another user is tracked independently.
	if !s.acceptTOTP(2, secret, code, now) {
		t.Fatal("replay tracking must be per user")
	}
	// The next time-step's code is still accepted for user 1.
	next := now.Add(30 * time.Second)
	if !s.acceptTOTP(1, secret, ComputeTOTP(key, step+1), next) {
		t.Fatal("a fresh code from a newer time-step must be accepted")
	}
	// Stateless validator remains usable.
	if !ValidateTOTP(secret, code, now) {
		t.Fatal("ValidateTOTP must still accept a valid code")
	}
}

func TestAcceptTOTPMapStaysBounded(t *testing.T) {
	key := []byte("12345678901234567890")
	secret := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(key)
	old := time.Unix(1_700_000_010, 0).UTC()
	s := &Service{usedTOTP: map[int64]usedTOTPEntry{}}
	for i := int64(0); i < maxUsedTOTPEntries; i++ {
		s.usedTOTP[1000+i] = usedTOTPEntry{step: old.Unix()/30 - 100, secret: secret}
	}
	now := old
	if !s.acceptTOTP(1, secret, ComputeTOTP(key, now.Unix()/30), now) {
		t.Fatal("valid code must be accepted")
	}
	if len(s.usedTOTP) != 1 {
		t.Fatalf("stale entries must be swept, have %d", len(s.usedTOTP))
	}
}
