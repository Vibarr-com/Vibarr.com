package db

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

func TestMaintainPrunesOldTranscodesAndInvitesAndPreservesActive(t *testing.T) {
	dir := t.TempDir()
	m, err := Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	ctx := context.Background()
	now := time.Date(2026, 12, 14, 4, 0, 0, 0, time.UTC)
	old120d := now.Add(-120 * 24 * time.Hour).Format(time.RFC3339Nano)
	old45d := now.Add(-45 * 24 * time.Hour).Format(time.RFC3339Nano)
	recent3d := now.Add(-3 * 24 * time.Hour).Format(time.RFC3339Nano)
	expOld := now.Add(-45 * 24 * time.Hour).Unix()
	expFuture := now.Add(7 * 24 * time.Hour).Unix()

	if err := m.WriteMain(ctx, func(tx *sql.Tx) error {
		// Transcode jobs: 2 old terminal (>90d) should prune; 1 recent completed + 1 old queued must stay.
		for _, tc := range []struct {
			rel, state, upd string
		}{
			{"Movies/OldDone.mkv", "completed", old120d},
			{"Movies/OldFail.mkv", "failed", old120d},
			{"Movies/RecentDone.mkv", "completed", recent3d},
			{"Movies/StillQueued.mkv", "queued", old120d},
		} {
			if _, err := tx.ExecContext(ctx,
				"INSERT INTO transcode_jobs (rel_path, preset_id, state, created_at, updated_at) VALUES (?, '1080p-hevc-direct', ?, ?, ?)",
				tc.rel, tc.state, tc.upd, tc.upd,
			); err != nil {
				return err
			}
		}

		// User invites: 1 expired >30d ago + 1 old revoked >30d ago should prune; 1 active future invite must stay.
		for _, inv := range []struct {
			hash, pref string
			revoked    int
			exp        int64
			created    string
		}{
			{"h_expired_old", "EXP1", 0, expOld, old120d},
			{"h_revoked_old", "REV1", 1, expFuture, old45d},
			{"h_active", "ACT1", 0, expFuture, recent3d},
		} {
			if _, err := tx.ExecContext(ctx,
				"INSERT INTO user_invites (code_hash, code_prefix, role, revoked, expires_at, created_at) VALUES (?, ?, 'member', ?, ?, ?)",
				inv.hash, inv.pref, inv.revoked, inv.exp, inv.created,
			); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	rep := m.Maintain(ctx, now)
	if rep.OldTranscodesPruned != 2 {
		t.Fatalf("OldTranscodesPruned = %d, want 2", rep.OldTranscodesPruned)
	}
	if rep.OldInvitesPruned != 2 {
		t.Fatalf("OldInvitesPruned = %d, want 2", rep.OldInvitesPruned)
	}

	var txLeft, invLeft int
	_ = m.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM transcode_jobs").Scan(&txLeft)
	_ = m.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM user_invites").Scan(&invLeft)
	if txLeft != 2 || invLeft != 1 {
		t.Fatalf("remaining counts transcode_jobs=%d user_invites=%d, want 2/1", txLeft, invLeft)
	}

	// Second idle run should prune 0 rows and remain healthy.
	rep2 := m.Maintain(ctx, now)
	if rep2.OldTranscodesPruned != 0 || rep2.OldInvitesPruned != 0 || rep2.OldEventsPruned != 0 {
		t.Fatalf("expected zero pruned rows on idle second run, got %+v", rep2)
	}
	if !rep2.MainCheckpointed || !rep2.ActivityCheckpointed {
		t.Fatalf("expected WAL checkpoints on idle run, got %+v", rep2)
	}
}
