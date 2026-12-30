package auth

import (
	"testing"
	"time"
)

func pairTestDevice(t *testing.T, f *passkeyFixture, userID int64, hash string) {
	t.Helper()
	if _, err := f.dbm.Main.ExecContext(f.ctx,
		`INSERT INTO watch_devices (user_id, device_name, platform, token_prefix, token_hash, created_at, revoked_at)
		 VALUES (?, 'Living Room TV', 'apple', 'vbr_dev', ?, ?, '')`, userID, hash, time.Now().UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
}

func activeTestDevices(t *testing.T, f *passkeyFixture, userID int64) int {
	t.Helper()
	var n int
	if err := f.dbm.Main.QueryRowContext(f.ctx, "SELECT COUNT(*) FROM watch_devices WHERE user_id = ? AND revoked_at = ''", userID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestChangingAMemberToAKidSignsOutTheirPairedDevices(t *testing.T) {
	f := newPasskeyFixture(t)
	pairTestDevice(t, f, f.member.ID, "hash-member-tv")
	pairTestDevice(t, f, f.member.ID, "hash-member-phone")
	pairTestDevice(t, f, f.owner.ID, "hash-owner-tv")

	quota := 3
	if err := f.svc.UpdateHouseholdUser(f.ctx, f.member.ID, UpdateUserInput{WeeklyQuota: &quota}); err != nil {
		t.Fatal(err)
	}
	if n := activeTestDevices(t, f, f.member.ID); n != 2 {
		t.Fatalf("an edit that keeps the role left %d paired devices, want 2", n)
	}

	kid := "kid"
	if err := f.svc.UpdateHouseholdUser(f.ctx, f.member.ID, UpdateUserInput{Role: &kid}); err != nil {
		t.Fatal(err)
	}
	if n := activeTestDevices(t, f, f.member.ID); n != 0 {
		t.Fatalf("%d paired devices still work after the account became a kid account", n)
	}
	if n := activeTestDevices(t, f, f.owner.ID); n != 1 {
		t.Fatalf("another account's paired devices = %d, want 1", n)
	}
}
