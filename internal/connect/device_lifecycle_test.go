package connect

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/db"
)

func newConnectTestService(t *testing.T) (*Service, *db.Manager, *auth.User) {
	t.Helper()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	owner, err := auth.NewService(dbm, 168).CreateOwner(context.Background(), "alice", "SecretPass123!")
	if err != nil {
		t.Fatalf("CreateOwner: %v", err)
	}
	return NewService(dbm), dbm, owner
}

func pairTestDevice(t *testing.T, svc *Service, userID int64) RedeemResult {
	t.Helper()
	ctx := context.Background()
	qr, err := svc.CreateQRPairPass(ctx, userID, "sid", "Home", "https://media.example.com")
	if err != nil {
		t.Fatalf("CreateQRPairPass: %v", err)
	}
	res, err := svc.RedeemQRPairPass(ctx, qr.Payload, "Phone", "ios", "1.0", "")
	if err != nil {
		t.Fatalf("RedeemQRPairPass: %v", err)
	}
	return res
}

func TestConnectValidateServerURL(t *testing.T) {
	good := map[string]string{
		"https://media.example.com/":     "https://media.example.com",
		"http://192.168.1.20:8080":       "http://192.168.1.20:8080",
		" https://host.example/vibarr/ ": "https://host.example/vibarr",
		"http://[2001:db8::1]:9000":      "http://[2001:db8::1]:9000",
	}
	for in, want := range good {
		got, err := ValidateServerURL(in)
		if err != nil || got != want {
			t.Errorf("ValidateServerURL(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	bad := []string{
		"", "javascript:alert(1)", "ftp://host", "file:///etc/passwd", "https://user:pw@host",
		"https://host/?next=evil", "https://host/#frag", "//host", "https://", "https://host:0",
		"https://host:99999", "https://ho st", "data:text/html,hi", "https://host\\evil",
	}
	for _, in := range bad {
		if _, err := ValidateServerURL(in); !errors.Is(err, ErrInvalidServerURL) {
			t.Errorf("ValidateServerURL(%q) err = %v, want ErrInvalidServerURL", in, err)
		}
	}
}

func TestConnectQRPassRejectsBadServerURL(t *testing.T) {
	svc, _, owner := newConnectTestService(t)
	if _, err := svc.CreateQRPairPass(context.Background(), owner.ID, "sid", "Home", "javascript:alert(1)"); !errors.Is(err, ErrInvalidServerURL) {
		t.Fatalf("CreateQRPairPass with bad URL err = %v", err)
	}
}

func TestConnectExpiredCodesAreDistinguishable(t *testing.T) {
	svc, dbm, owner := newConnectTestService(t)
	ctx := context.Background()
	qr, err := svc.CreateQRPairPass(ctx, owner.ID, "sid", "Home", "https://media.example.com")
	if err != nil {
		t.Fatal(err)
	}
	qc, err := svc.StartQuickConnect(ctx, "TV", "tvos")
	if err != nil {
		t.Fatal(err)
	}
	if qc.IntervalSeconds <= 0 {
		t.Fatalf("quick connect start must tell the TV how often to poll, got %d", qc.IntervalSeconds)
	}
	if _, err := dbm.Main.Exec("UPDATE watch_pair_codes SET expires_at = '2000-01-01T00:00:00Z'"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RedeemQRPairPass(ctx, qr.Payload, "Phone", "ios", "1", ""); !errors.Is(err, ErrCodeExpired) || !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("expired QR err = %v, want ErrCodeExpired wrapping ErrInvalidCode", err)
	}
	if _, err := svc.PollQuickConnect(ctx, qc.PollSecret, ""); !errors.Is(err, ErrCodeExpired) {
		t.Fatalf("expired poll err = %v, want ErrCodeExpired", err)
	}
	if _, err := svc.PollQuickConnect(ctx, QuickPollPrefix+"unknown", ""); errors.Is(err, ErrCodeExpired) || !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("unknown poll secret err = %v, want plain ErrInvalidCode", err)
	}
}

func TestConnectDeviceLimitIsTyped(t *testing.T) {
	svc, dbm, owner := newConnectTestService(t)
	for i := 0; i < maxDevicesPerUser; i++ {
		if _, err := dbm.Main.Exec(
			"INSERT INTO watch_devices (user_id, device_name, platform, app_version, token_prefix, token_hash, created_at) VALUES (?, 'd', 'ios', '', 'p', ?, '2026-01-01T00:00:00Z')",
			owner.ID, hashStr(string(rune('a'+i))),
		); err != nil {
			t.Fatal(err)
		}
	}
	qr, err := svc.CreateQRPairPass(context.Background(), owner.ID, "sid", "Home", "https://media.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RedeemQRPairPass(context.Background(), qr.Payload, "Phone", "ios", "1", ""); !errors.Is(err, ErrDeviceLimit) {
		t.Fatalf("redeem over the device cap err = %v, want ErrDeviceLimit", err)
	}
}

func TestConnectQuickPollReturnsDeviceIdentity(t *testing.T) {
	svc, _, owner := newConnectTestService(t)
	ctx := context.Background()
	qc, err := svc.StartQuickConnect(ctx, "TV", "tvos")
	if err != nil {
		t.Fatal(err)
	}
	approved, err := svc.ApproveQuickConnect(ctx, owner.ID, qc.DisplayCode)
	if err != nil {
		t.Fatal(err)
	}
	res, err := svc.PollQuickConnect(ctx, qc.PollSecret, "")
	if err != nil || res.Device == nil {
		t.Fatalf("poll: %+v %v", res, err)
	}
	if res.Device.ID != approved.ID || res.Device.TokenPrefix == "" {
		t.Fatalf("poll device = %+v, want id %d and a token prefix", res.Device, approved.ID)
	}
}

func TestConnectRotateDeviceTokenInvalidatesOldToken(t *testing.T) {
	svc, _, owner := newConnectTestService(t)
	ctx := context.Background()
	paired := pairTestDevice(t, svc, owner.ID)

	rotated, err := svc.RotateDeviceToken(ctx, paired.Device.ID, owner.ID)
	if err != nil {
		t.Fatalf("RotateDeviceToken: %v", err)
	}
	if rotated.DeviceToken == paired.DeviceToken || rotated.Device.ID != paired.Device.ID {
		t.Fatalf("rotation must issue a new token for the same device: %+v", rotated)
	}
	if _, err := svc.AuthenticateDevice(ctx, paired.DeviceToken, ""); !errors.Is(err, ErrDeviceUnauthorized) {
		t.Fatalf("old token after rotation err = %v", err)
	}
	if _, err := svc.AuthenticateDevice(ctx, rotated.DeviceToken, ""); err != nil {
		t.Fatalf("new token after rotation: %v", err)
	}
	if _, err := svc.RotateDeviceToken(ctx, paired.Device.ID, owner.ID+99); !errors.Is(err, ErrDeviceUnauthorized) {
		t.Fatalf("rotating another user's device err = %v", err)
	}
}

func TestConnectLookupDeviceHonoursRevocation(t *testing.T) {
	svc, _, owner := newConnectTestService(t)
	ctx := context.Background()
	paired := pairTestDevice(t, svc, owner.ID)
	if _, err := svc.LookupDevice(ctx, paired.Device.ID, owner.ID); err != nil {
		t.Fatalf("LookupDevice active: %v", err)
	}
	if _, err := svc.LookupDevice(ctx, paired.Device.ID, owner.ID+1); !errors.Is(err, ErrDeviceUnauthorized) {
		t.Fatalf("LookupDevice wrong user err = %v", err)
	}
	if err := svc.RevokeDevice(ctx, paired.Device.ID, owner.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.LookupDevice(ctx, paired.Device.ID, owner.ID); !errors.Is(err, ErrDeviceUnauthorized) {
		t.Fatalf("LookupDevice revoked err = %v", err)
	}
}
