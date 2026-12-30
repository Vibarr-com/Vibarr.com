package connect

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/db"
)

func TestQRAndAppleTVQuickConnectLifecycle(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	authSvc := auth.NewService(dbm, 168)
	owner, err := authSvc.CreateOwner(ctx, "alice", "SecretPass123!")
	if err != nil {
		t.Fatalf("SetupOwner: %v", err)
	}
	svc := NewService(dbm)

	// 1. QR Pairing (iPhone / iPad)
	qr, err := svc.CreateQRPairPass(ctx, owner.ID, "vbr-sid-1", "Alice Cinema", "https://alice.example.com")
	if err != nil {
		t.Fatalf("CreateQRPairPass: %v", err)
	}
	if !strings.HasPrefix(qr.Payload, QRPayloadPrefix) {
		t.Fatalf("unexpected QR payload: %q", qr.Payload)
	}
	redeemed, err := svc.RedeemQRPairPass(ctx, qr.Payload, "Alice's iPhone", "ios", "1.0.0", "203.0.113.5")
	if err != nil {
		t.Fatalf("RedeemQRPairPass: %v", err)
	}
	if !strings.HasPrefix(redeemed.DeviceToken, DeviceTokenPrefix) {
		t.Fatalf("unexpected device token: %q", redeemed.DeviceToken)
	}
	// Single-use QR must reject second redeem.
	if _, err := svc.RedeemQRPairPass(ctx, qr.Payload, "Attacker", "ios", "1.0", "198.51.100.1"); !errors.Is(err, ErrCodeAlreadyClaimed) {
		t.Fatalf("second QR redeem = %v, want ErrCodeAlreadyClaimed", err)
	}
	authed, err := svc.AuthenticateDevice(ctx, redeemed.DeviceToken, "203.0.113.5")
	if err != nil || authed.User.Username != "alice" || authed.User.AuthMethod != "watch_device" {
		t.Fatalf("AuthenticateDevice failed: %+v err=%v", authed, err)
	}

	// 2. 6-Char Apple TV Quick Connect
	qc, err := svc.StartQuickConnect(ctx, "Living Room Apple TV", "tvos")
	if err != nil {
		t.Fatalf("StartQuickConnect: %v", err)
	}
	if len(qc.DisplayCode) != 7 || qc.DisplayCode[3] != '-' {
		t.Fatalf("unexpected display code format: %q", qc.DisplayCode)
	}
	// Poll before approval returns pending.
	p1, err := svc.PollQuickConnect(ctx, qc.PollSecret, "203.0.113.9")
	if err != nil || p1.Status != "pending" || p1.DeviceToken != "" {
		t.Fatalf("poll pending = %+v err=%v", p1, err)
	}
	// Owner approves the 6-char code (tolerant of lowercase/no dash).
	approvedDev, err := svc.ApproveQuickConnect(ctx, owner.ID, strings.ToLower(strings.ReplaceAll(qc.DisplayCode, "-", "")))
	if err != nil {
		t.Fatalf("ApproveQuickConnect: %v", err)
	}
	// Verify issued_token is encrypted at rest in SQLite before claim.
	var storedTok string
	if err := dbm.Main.QueryRowContext(ctx, "SELECT issued_token FROM watch_pair_codes WHERE display_code = ?", qc.DisplayCode).Scan(&storedTok); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(storedTok, "v1:") {
		t.Fatalf("issued_token not sealed by vault: %q", storedTok)
	}
	// Apple TV polls and receives the token exactly once; issued_token is wiped immediately.
	p2, err := svc.PollQuickConnect(ctx, qc.PollSecret, "203.0.113.9")
	if err != nil || p2.Status != "approved" || !strings.HasPrefix(p2.DeviceToken, DeviceTokenPrefix) {
		t.Fatalf("poll approved = %+v err=%v", p2, err)
	}
	_ = dbm.Main.QueryRowContext(ctx, "SELECT issued_token FROM watch_pair_codes WHERE display_code = ?", qc.DisplayCode).Scan(&storedTok)
	if storedTok != "" {
		t.Fatalf("issued_token not wiped after claim: %q", storedTok)
	}
	// Second poll must fail (one-time claim).
	if _, err := svc.PollQuickConnect(ctx, qc.PollSecret, "203.0.113.9"); !errors.Is(err, ErrCodeAlreadyClaimed) {
		t.Fatalf("second poll = %v, want ErrCodeAlreadyClaimed", err)
	}

	// 3. Revoke Apple TV immediately invalidates its token.
	if err := svc.RevokeDevice(ctx, approvedDev.ID, owner.ID, true); err != nil {
		t.Fatalf("RevokeDevice: %v", err)
	}
	if _, err := svc.AuthenticateDevice(ctx, p2.DeviceToken, "203.0.113.9"); !errors.Is(err, ErrDeviceUnauthorized) {
		t.Fatalf("revoked device auth = %v, want ErrDeviceUnauthorized", err)
	}
}
