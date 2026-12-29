package auth_test

import (
	"context"
	"testing"
	"time"
)

// "Other devices were signed out" must include TV and phone apps paired with the account, so a
// password change after a lost or shared device really closes every way in.
func TestChangePasswordSignsOutPairedDevices(t *testing.T) {
	svc, _, dbm := newRevokeTestService(t)
	ctx := context.Background()
	owner, err := svc.CreateOwner(ctx, "owner", "OriginalPass123!")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	for i, uid := range []int64{owner.ID, owner.ID} {
		if _, err := dbm.Main.ExecContext(ctx,
			`INSERT INTO watch_devices (user_id, device_name, platform, token_prefix, token_hash, created_at, revoked_at)
			 VALUES (?, 'Living Room TV', 'apple', 'vbr_dev', ?, ?, '')`, uid, "hash-device-"+string(rune('a'+i)), now); err != nil {
			t.Fatal(err)
		}
	}
	sessions, devices, err := svc.ChangePassword(ctx, owner.ID, "OriginalPass123!", "AnotherPass123!", "")
	if err != nil {
		t.Fatal(err)
	}
	if sessions != 0 || devices != 2 {
		t.Fatalf("signed out sessions=%d devices=%d, want 0 and 2", sessions, devices)
	}
	var active int
	if err := dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM watch_devices WHERE user_id = ? AND revoked_at = ''", owner.ID).Scan(&active); err != nil {
		t.Fatal(err)
	}
	if active != 0 {
		t.Fatalf("%d paired devices still signed in after a password change", active)
	}
}
