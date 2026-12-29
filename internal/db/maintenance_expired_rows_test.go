package db

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

func TestManagerMaintainPrunesExpiredRowsAndCheckpointsWAL(t *testing.T) {
	dir := t.TempDir()
	m, err := Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	ctx := context.Background()
	now := time.Date(2026, 12, 12, 18, 0, 0, 0, time.UTC)
	past1h := now.Add(-1 * time.Hour).Format(time.RFC3339Nano)
	future24h := now.Add(24 * time.Hour).Format(time.RFC3339Nano)
	old20d := now.Add(-20 * 24 * time.Hour).Format(time.RFC3339Nano)
	recent2d := now.Add(-2 * 24 * time.Hour).Format(time.RFC3339Nano)
	old40d := now.Add(-40 * 24 * time.Hour).Format(time.RFC3339Nano)

	if err := m.WriteMain(ctx, func(tx *sql.Tx) error {
		var uid int64
		if err := tx.QueryRowContext(ctx,
			"INSERT INTO users (username, password_hash, role, created_at) VALUES ('owner', 'hash', 'owner', ?) RETURNING id",
			old40d,
		).Scan(&uid); err != nil {
			return err
		}
		// 1 expired, 1 corrupt-timestamp, 1 active session
		for _, s := range [][2]string{
			{"tok_expired", past1h},
			{"tok_corrupt", "not-a-timestamp"},
			{"tok_active", future24h},
		} {
			if _, err := tx.ExecContext(ctx,
				"INSERT INTO sessions (token_hash, user_id, created_at, expires_at) VALUES (?, ?, ?, ?)",
				s[0], uid, old20d, s[1],
			); err != nil {
				return err
			}
		}
		// 2 old terminal jobs (should prune), 1 recent done job (keep), 1 old queued job (keep)
		for _, j := range []struct {
			state, upd string
		}{
			{"done", old20d},
			{"failed", old20d},
			{"done", recent2d},
			{"queued", old20d},
		} {
			if _, err := tx.ExecContext(ctx,
				"INSERT INTO jobs (kind, payload_json, state, run_after, created_at, updated_at) VALUES ('test', '{}', ?, ?, ?, ?)",
				j.state, j.upd, j.upd, j.upd,
			); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := m.WriteActivity(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO events (type, ts, data_json) VALUES ('old.ev', ?, '{}'), ('new.ev', ?, '{}')",
			old40d, recent2d,
		); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	rep := m.Maintain(ctx, now)
	if rep.ExpiredSessionsPruned != 2 {
		t.Fatalf("ExpiredSessionsPruned = %d, want 2", rep.ExpiredSessionsPruned)
	}
	if rep.OldJobsPruned != 2 {
		t.Fatalf("OldJobsPruned = %d, want 2", rep.OldJobsPruned)
	}
	if rep.OldEventsPruned != 1 {
		t.Fatalf("OldEventsPruned = %d, want 1", rep.OldEventsPruned)
	}
	if !rep.MainCheckpointed || !rep.ActivityCheckpointed {
		t.Fatalf("expected both WALs checkpointed, got %+v", rep)
	}

	var sessLeft, jobsLeft, evLeft int
	_ = m.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM sessions").Scan(&sessLeft)
	_ = m.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM jobs").Scan(&jobsLeft)
	_ = m.Activity.QueryRowContext(ctx, "SELECT COUNT(*) FROM events").Scan(&evLeft)
	if sessLeft != 1 || jobsLeft != 2 || evLeft != 1 {
		t.Fatalf("remaining counts sess=%d jobs=%d events=%d, want 1/2/1", sessLeft, jobsLeft, evLeft)
	}
}
