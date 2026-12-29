package connect

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/vibarr/vibarr/internal/db"
)

func TestExpiredApprovedQuickConnectRevokesOrphanDevice(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	var uid int64
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `INSERT INTO users (username, password_hash, role, created_at) VALUES ('owner', 'hash', 'owner', '2026-01-01T00:00:00Z')`)
		if err != nil {
			return err
		}
		uid, err = res.LastInsertId()
		return err
	}); err != nil {
		t.Fatal(err)
	}

	svc := NewService(dbm)
	started, err := svc.StartQuickConnect(ctx, "Living Room TV", "tvos")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ApproveQuickConnect(ctx, uid, started.DisplayCode); err != nil {
		t.Fatal(err)
	}

	// Expire the approved quick-connect code before the TV ever polls it.
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE watch_pair_codes SET expires_at = '2020-01-01T00:00:00Z' WHERE display_code = ?", started.DisplayCode)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := svc.PollQuickConnect(ctx, started.PollSecret, "192.168.1.50"); !errors.Is(err, ErrCodeExpired) {
		t.Fatalf("PollQuickConnect on expired approval = %v, want ErrCodeExpired", err)
	}

	devs, err := svc.ListDevices(ctx, uid, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(devs) != 0 {
		t.Fatalf("expected unclaimed expired quick-connect device to be revoked, found %d active devices", len(devs))
	}
}

func TestRedeemQRPairPassCapsPayloadAndSanitizesUTF8(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	svc := NewService(dbm)

	huge := QRPayloadPrefix + strings.Repeat("A", 5000)
	if _, err := svc.RedeemQRPairPass(context.Background(), huge, "Phone", "ios", "1.0", ""); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("expected ErrInvalidCode for oversized QR payload, got %v", err)
	}

	multi := strings.Repeat("映画", 20) // 60 bytes of 3-byte runes
	got := sanitizeText(multi, 10)
	if len(got) > 10 || !utf8.ValidString(got) {
		t.Fatalf("sanitizeText produced invalid UTF-8 or exceeded cap: %q (len=%d)", got, len(got))
	}
}

func TestPairedDevicePreservesOnDemandPermissions(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	var uid int64
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			INSERT INTO users (username, password_hash, role, can_stream_ondemand, ondemand_vpn_warn_dismissed, created_at)
			VALUES ('member1', 'hash', 'member', 1, 1, '2026-01-01T00:00:00Z')`)
		if err != nil {
			return err
		}
		uid, err = res.LastInsertId()
		return err
	}); err != nil {
		t.Fatal(err)
	}

	svc := NewService(dbm)
	started, err := svc.StartQuickConnect(ctx, "Apple TV", "tvos")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ApproveQuickConnect(ctx, uid, started.DisplayCode); err != nil {
		t.Fatal(err)
	}
	claimed, err := svc.PollQuickConnect(ctx, started.PollSecret, "192.168.1.50")
	if err != nil {
		t.Fatal(err)
	}
	authed, err := svc.AuthenticateDevice(ctx, claimed.DeviceToken, "192.168.1.50")
	if err != nil {
		t.Fatal(err)
	}
	if !authed.User.CanStreamOnDemand || !authed.User.OnDemandVPNWarnDismissed {
		t.Fatalf("expected paired device to preserve on-demand flags, got can_stream=%v vpn_warn=%v",
			authed.User.CanStreamOnDemand, authed.User.OnDemandVPNWarnDismissed)
	}
}

func TestStartQuickConnectEnforcesCapWithoutEvictingExistingCodes(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	svc := NewService(dbm)
	first, err := svc.StartQuickConnect(ctx, "Living Room TV", "tvos")
	if err != nil {
		t.Fatal(err)
	}
	// Fill remaining pending slots up to maxPendingQuickConnects.
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		for i := 1; i < maxPendingQuickConnects; i++ {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO watch_pair_codes (mode, code_hash, display_code, user_id, device_name, platform, status, expires_at, created_at)
				VALUES ('quick_connect', ?, ?, 0, 'TV', 'tvos', 'pending', '2099-01-01T00:00:00Z', '2026-12-21T00:00:00Z')`,
				hashStr("fill-"+string(rune(i))+strings.Repeat("x", 10)+strings.Repeat("0", i%5)),
				"ZZ"+strings.Repeat("A", 4)+string(rune('0'+i%10))+string(rune('A'+(i/10)%26))+string(rune('A'+(i/260)%26)),
			); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.StartQuickConnect(ctx, "Attacker", "web"); !errors.Is(err, ErrTooManyPending) {
		t.Fatalf("StartQuickConnect past pending cap = %v, want ErrTooManyPending", err)
	}
	// Legitimate first TV code must still be present and un-evicted.
	var stillThere int
	_ = dbm.ReadMain().QueryRowContext(ctx,
		"SELECT COUNT(*) FROM watch_pair_codes WHERE display_code = ? AND status = 'pending'", first.DisplayCode,
	).Scan(&stillThere)
	if stillThere != 1 {
		t.Fatalf("legitimate pending quick-connect code was evicted")
	}
}
