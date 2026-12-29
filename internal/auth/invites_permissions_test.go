package auth_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/db"
)

func openInvitePermTestEnv(t *testing.T) (*db.Manager, *auth.Service, int64) {
	t.Helper()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	svc := auth.NewService(dbm, 168)
	owner, err := svc.CreateOwner(context.Background(), "admin", "OwnerPass123!")
	if err != nil {
		t.Fatalf("CreateOwner: %v", err)
	}
	return dbm, svc, owner.ID
}

func TestInvitePermissionsTransferOnAccept(t *testing.T) {
	_, svc, ownerID := openInvitePermTestEnv(t)
	ctx := context.Background()

	before := time.Now().UTC()
	res, err := svc.CreateInvite(ctx, ownerID, auth.CreateInviteInput{
		Label:              "Weekend Guest",
		Role:               "member",
		WeeklyQuota:        250,
		QuotaPeriod:        "daily",
		AutoApprove:        true,
		CanStreamOnDemand:  true,
		CanDownload:        true,
		MaxStreams:         3,
		AccountExpiresDays: 14,
		MaxRating:          "PG-13",
		MaxUses:            2,
		ExpiresHours:       48,
	})
	if err != nil {
		t.Fatalf("CreateInvite: %v", err)
	}
	if !res.Invite.CanStreamOnDemand || !res.Invite.CanDownload || res.Invite.MaxStreams != 3 ||
		res.Invite.QuotaPeriod != "daily" || res.Invite.AccountExpiresDays != 14 || res.Invite.WeeklyQuota != 250 {
		t.Fatalf("unexpected created invite: %+v", res.Invite)
	}

	list, err := svc.ListInvites(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("ListInvites: len=%d err=%v", len(list), err)
	}
	gotInv := list[0]
	if !gotInv.CanStreamOnDemand || !gotInv.CanDownload || gotInv.MaxStreams != 3 ||
		gotInv.QuotaPeriod != "daily" || gotInv.AccountExpiresDays != 14 {
		t.Fatalf("ListInvites lost fields: %+v", gotInv)
	}

	prev, err := svc.LookupInvite(ctx, res.Code)
	if err != nil {
		t.Fatalf("LookupInvite: %v", err)
	}
	if !prev.CanStreamOnDemand || !prev.CanDownload || prev.MaxStreams != 3 ||
		prev.QuotaPeriod != "daily" || prev.AccountExpiresDays != 14 {
		t.Fatalf("LookupInvite lost fields: %+v", prev)
	}

	created, err := svc.AcceptInvite(ctx, auth.AcceptInviteInput{
		Code:     res.Code,
		Username: "guest1",
		Password: "GuestPassword1!",
	})
	if err != nil {
		t.Fatalf("AcceptInvite: %v", err)
	}
	if !created.CanStreamOnDemand || !created.CanDownload || created.MaxStreams != 3 ||
		created.QuotaPeriod != "daily" || created.WeeklyQuota != 250 || !created.AutoApprove {
		t.Fatalf("AcceptInvite did not transfer permissions: %+v", created)
	}
	expTime, err := time.Parse(time.RFC3339, created.ExpiresAt)
	if err != nil {
		t.Fatalf("invalid expires_at %q: %v", created.ExpiresAt, err)
	}
	wantMin := before.AddDate(0, 0, 14).Add(-5 * time.Second)
	wantMax := time.Now().UTC().AddDate(0, 0, 14).Add(5 * time.Second)
	if expTime.Before(wantMin) || expTime.After(wantMax) {
		t.Fatalf("expires_at = %v, want between %v and %v", expTime, wantMin, wantMax)
	}

	tok, err := svc.CreateSession(ctx, created.ID)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	verified, err := svc.VerifySession(ctx, tok)
	if err != nil {
		t.Fatalf("VerifySession: %v", err)
	}
	if !verified.CanStreamOnDemand || !verified.CanDownload || verified.MaxStreams != 3 ||
		verified.QuotaPeriod != "daily" || verified.ExpiresAt != created.ExpiresAt {
		t.Fatalf("VerifySession mismatch: %+v", verified)
	}

	// Zero AccountExpiresDays leaves expires_at empty and defaults quota_period to weekly.
	noExpRes, err := svc.CreateInvite(ctx, ownerID, auth.CreateInviteInput{
		Role:        "member",
		WeeklyQuota: 500,
	})
	if err != nil {
		t.Fatalf("CreateInvite no-expiry: %v", err)
	}
	if noExpRes.Invite.QuotaPeriod != "weekly" {
		t.Fatalf("expected default quota_period=weekly, got %q", noExpRes.Invite.QuotaPeriod)
	}
	noExpUser, err := svc.AcceptInvite(ctx, auth.AcceptInviteInput{
		Code:     noExpRes.Code,
		Username: "permuser",
		Password: "PermPassword1!",
	})
	if err != nil {
		t.Fatalf("AcceptInvite no-expiry: %v", err)
	}
	if noExpUser.ExpiresAt != "" || noExpUser.CanStreamOnDemand || noExpUser.CanDownload || noExpUser.MaxStreams != 0 {
		t.Fatalf("unexpected defaults on accepted user: %+v", noExpUser)
	}
}

func TestInviteValidationBoundsAndFailClosed(t *testing.T) {
	_, svc, ownerID := openInvitePermTestEnv(t)
	ctx := context.Background()

	cases := []struct {
		name string
		in   auth.CreateInviteInput
	}{
		{"quota negative", auth.CreateInviteInput{Role: "member", WeeklyQuota: -1}},
		{"quota over 500", auth.CreateInviteInput{Role: "member", WeeklyQuota: 501}},
		{"invalid quota period", auth.CreateInviteInput{Role: "member", QuotaPeriod: "monthly"}},
		{"max_streams negative", auth.CreateInviteInput{Role: "member", MaxStreams: -1}},
		{"max_streams over 8", auth.CreateInviteInput{Role: "member", MaxStreams: 9}},
		{"account_expires_days negative", auth.CreateInviteInput{Role: "member", AccountExpiresDays: -1}},
		{"account_expires_days over 3650", auth.CreateInviteInput{Role: "member", AccountExpiresDays: 3651}},
		{"kid auto approve", auth.CreateInviteInput{Role: "kid", AutoApprove: true}},
		{"owner role", auth.CreateInviteInput{Role: "owner"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := svc.CreateInvite(ctx, ownerID, tc.in); err == nil {
				t.Fatalf("expected validation error for %+v", tc.in)
			}
		})
	}
}

func TestListUsersSessionDeviceCountsAndLastSeen(t *testing.T) {
	dbm, svc, _ := openInvitePermTestEnv(t)
	ctx := context.Background()

	member, err := svc.CreateHouseholdUser(ctx, auth.CreateUserInput{
		Username: "alice",
		Password: "AlicePassword1!",
		Role:     "member",
	})
	if err != nil {
		t.Fatalf("CreateHouseholdUser: %v", err)
	}

	// Two active sessions + one expired session.
	if _, err := svc.CreateSession(ctx, member.ID); err != nil {
		t.Fatalf("CreateSession 1: %v", err)
	}
	if _, err := svc.CreateSession(ctx, member.ID); err != nil {
		t.Fatalf("CreateSession 2: %v", err)
	}
	expiredAt := time.Now().UTC().Add(-1 * time.Hour).Format("2006-01-02T15:04:05.000000000Z")
	oldCreated := time.Now().UTC().Add(-2 * time.Hour).Format("2006-01-02T15:04:05.000000000Z")
	devSeen := time.Now().UTC().Add(2 * time.Minute).Truncate(time.Second).Format(time.RFC3339)

	err = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO sessions (token_hash, user_id, created_at, expires_at) VALUES (?, ?, ?, ?)",
			"expired_hash_1", member.ID, oldCreated, expiredAt,
		); err != nil {
			return err
		}
		// One active paired device with a newer last_seen_at, plus one revoked device.
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO watch_devices (user_id, device_name, platform, token_prefix, token_hash, last_seen_at, revoked_at, created_at)
			 VALUES (?, 'Living Room TV', 'apple', 'tok1', 'hash_dev_1', ?, '', ?)`,
			member.ID, devSeen, oldCreated,
		); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx,
			`INSERT INTO watch_devices (user_id, device_name, platform, token_prefix, token_hash, last_seen_at, revoked_at, created_at)
			 VALUES (?, 'Old Phone', 'apple', 'tok2', 'hash_dev_2', '', ?, ?)`,
			member.ID, oldCreated, oldCreated,
		)
		return err
	})
	if err != nil {
		t.Fatalf("seed sessions/devices: %v", err)
	}

	users, err := svc.ListUsers(ctx)
	if err != nil {
		t.Fatalf("ListUsers: %v", err)
	}
	var got *auth.HouseholdUser
	for i := range users {
		if users[i].ID == member.ID {
			got = &users[i]
			break
		}
	}
	if got == nil {
		t.Fatalf("member not found in ListUsers")
	}
	if got.ActiveSessions != 2 {
		t.Fatalf("ActiveSessions = %d, want 2", got.ActiveSessions)
	}
	if got.PairedDevices != 1 {
		t.Fatalf("PairedDevices = %d, want 1", got.PairedDevices)
	}
	if got.LastSeenAt != devSeen {
		t.Fatalf("LastSeenAt = %q, want %q", got.LastSeenAt, devSeen)
	}
}

func TestRevokeAllUserSessionsAndDevices(t *testing.T) {
	dbm, svc, ownerID := openInvitePermTestEnv(t)
	ctx := context.Background()

	member, err := svc.CreateHouseholdUser(ctx, auth.CreateUserInput{
		Username: "bob",
		Password: "BobPassword1!",
		Role:     "member",
	})
	if err != nil {
		t.Fatalf("CreateHouseholdUser: %v", err)
	}
	ownerTok, err := svc.CreateSession(ctx, ownerID)
	if err != nil {
		t.Fatalf("owner CreateSession: %v", err)
	}
	memTok1, err := svc.CreateSession(ctx, member.ID)
	if err != nil {
		t.Fatalf("member CreateSession 1: %v", err)
	}
	memTok2, err := svc.CreateSession(ctx, member.ID)
	if err != nil {
		t.Fatalf("member CreateSession 2: %v", err)
	}

	nowStr := time.Now().UTC().Format(time.RFC3339)
	err = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO watch_devices (user_id, device_name, platform, token_prefix, token_hash, last_seen_at, revoked_at, created_at)
			 VALUES (?, 'iPad', 'apple', 'p1', 'h_ipad', ?, '', ?)`,
			member.ID, nowStr, nowStr,
		); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx,
			`INSERT INTO watch_pair_codes (mode, code_hash, display_code, user_id, device_name, platform, status, expires_at, created_at)
			 VALUES ('qr', 'pair_hash_1', '123456', ?, 'iPad', 'apple', 'pending', ?, ?)`,
			member.ID, nowStr, nowStr,
		)
		return err
	})
	if err != nil {
		t.Fatalf("seed device/pair code: %v", err)
	}

	if _, err := svc.RevokeAllUserSessions(ctx, 999999); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("missing user: got %v, want sql.ErrNoRows", err)
	}

	n, err := svc.RevokeAllUserSessions(ctx, member.ID)
	if err != nil {
		t.Fatalf("RevokeAllUserSessions: %v", err)
	}
	if n != 2 {
		t.Fatalf("revoked sessions = %d, want 2", n)
	}
	if _, err := svc.VerifySession(ctx, memTok1); err == nil {
		t.Fatalf("member session 1 still valid after revoke")
	}
	if _, err := svc.VerifySession(ctx, memTok2); err == nil {
		t.Fatalf("member session 2 still valid after revoke")
	}
	if _, err := svc.VerifySession(ctx, ownerTok); err != nil {
		t.Fatalf("owner session was affected by revoking member sessions: %v", err)
	}

	devN, err := svc.RevokeUserWatchDevices(ctx, member.ID)
	if err != nil {
		t.Fatalf("RevokeUserWatchDevices: %v", err)
	}
	if devN != 1 {
		t.Fatalf("revoked devices = %d, want 1", devN)
	}
	var pairCount int
	if err := dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM watch_pair_codes WHERE user_id = ?", member.ID).Scan(&pairCount); err != nil {
		t.Fatalf("count pair codes: %v", err)
	}
	if pairCount != 0 {
		t.Fatalf("expected pair codes cleared, got %d", pairCount)
	}
}

func TestRevokeAllInvitesReturnsCount(t *testing.T) {
	_, svc, ownerID := openInvitePermTestEnv(t)
	ctx := context.Background()

	inv1, err := svc.CreateInvite(ctx, ownerID, auth.CreateInviteInput{Role: "member"})
	if err != nil {
		t.Fatalf("CreateInvite 1: %v", err)
	}
	inv2, err := svc.CreateInvite(ctx, ownerID, auth.CreateInviteInput{Role: "kid"})
	if err != nil {
		t.Fatalf("CreateInvite 2: %v", err)
	}
	inv3, err := svc.CreateInvite(ctx, ownerID, auth.CreateInviteInput{Role: "member"})
	if err != nil {
		t.Fatalf("CreateInvite 3: %v", err)
	}
	if err := svc.RevokeInvite(ctx, inv1.Invite.ID); err != nil {
		t.Fatalf("RevokeInvite 1: %v", err)
	}

	n, err := svc.RevokeAllInvites(ctx)
	if err != nil {
		t.Fatalf("RevokeAllInvites: %v", err)
	}
	if n != 2 {
		t.Fatalf("RevokeAllInvites revoked %d, want 2", n)
	}
	for _, code := range []string{inv2.Code, inv3.Code} {
		if _, err := svc.LookupInvite(ctx, code); !errors.Is(err, auth.ErrInviteInvalid) {
			t.Fatalf("expected ErrInviteInvalid after RevokeAllInvites, got %v", err)
		}
	}
	// Second call is idempotent and returns 0.
	n2, err := svc.RevokeAllInvites(ctx)
	if err != nil || n2 != 0 {
		t.Fatalf("second RevokeAllInvites: n=%d err=%v, want 0, nil", n2, err)
	}
}
