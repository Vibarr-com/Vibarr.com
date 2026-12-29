package auth

import (
	"context"
	"testing"
	"time"
)

func TestSetupTOTPSweepsExpiredPendingSecrets(t *testing.T) {
	s := &Service{}
	s.pendingTOTP = map[int64]pendingTOTPEntry{
		1: {secret: "OLD1", expiresAt: time.Now().Add(-time.Minute)},
		2: {secret: "OLD2", expiresAt: time.Now().Add(-time.Hour)},
		3: {secret: "LIVE", expiresAt: time.Now().Add(5 * time.Minute)},
	}
	if _, _, err := s.SetupTOTP(context.Background(), 9, "owner"); err != nil {
		t.Fatalf("SetupTOTP: %v", err)
	}
	s.pendingTOTPMu.Lock()
	defer s.pendingTOTPMu.Unlock()
	if _, ok := s.pendingTOTP[1]; ok {
		t.Error("expired pending secret 1 must be swept")
	}
	if _, ok := s.pendingTOTP[2]; ok {
		t.Error("expired pending secret 2 must be swept")
	}
	if _, ok := s.pendingTOTP[3]; !ok {
		t.Error("a live pending secret must be kept")
	}
	if _, ok := s.pendingTOTP[9]; !ok || len(s.pendingTOTP) != 2 {
		t.Errorf("expected live + new entries only, got %d", len(s.pendingTOTP))
	}
}
