package downloads

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestReleaseGrabbedTargetsRespectsSeasonPackBoundaries(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	now := "2026-12-22T00:00:00Z"
	var titleID, s2Ep1ID, dlS2ID int64
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		r, err := tx.ExecContext(ctx,
			`INSERT INTO titles (media_type, tmdb_id, title, year, monitored, created_at, updated_at) VALUES ('tv', 4242, 'Two Seasons', 2024, 1, ?, ?)`,
			now, now)
		if err != nil {
			return err
		}
		titleID, _ = r.LastInsertId()
		for se := 1; se <= 2; se++ {
			for ep := 1; ep <= 3; ep++ {
				er, err := tx.ExecContext(ctx,
					`INSERT INTO episodes (title_id, season_number, episode_number, status, created_at, updated_at) VALUES (?, ?, ?, 'grabbed', ?, ?)`,
					titleID, se, ep, now, now)
				if err != nil {
					return err
				}
				if se == 2 && ep == 1 {
					s2Ep1ID, _ = er.LastInsertId()
				}
			}
		}
		// Running show-level S01 pack (slot_id NULL, episode_id NULL).
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO downloads (title_id, release_title, protocol, state, created_at, updated_at) VALUES (?, 'Two.Seasons.S01.1080p.WEB-DL', 'usenet', 'downloading', ?, ?)`,
			titleID, now, now); err != nil {
			return err
		}
		// Failed S02 pack attached to S02E01.
		dr, err := tx.ExecContext(ctx,
			`INSERT INTO downloads (title_id, episode_id, release_title, protocol, state, created_at, updated_at) VALUES (?, ?, 'Two.Seasons.S02.1080p.WEB-DL', 'usenet', 'failed', ?, ?)`,
			titleID, s2Ep1ID, now, now)
		if err != nil {
			return err
		}
		dlS2ID, _ = dr.LastInsertId()
		ReleaseGrabbedTargetsTx(ctx, tx, dlS2ID, &titleID, 0, s2Ep1ID, now)
		return nil
	}); err != nil {
		t.Fatalf("seed/release: %v", err)
	}

	var s1Grabbed, s2Missing int
	_ = dbm.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM episodes WHERE title_id = ? AND season_number = 1 AND status = 'grabbed'", titleID).Scan(&s1Grabbed)
	_ = dbm.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM episodes WHERE title_id = ? AND season_number = 2 AND status = 'missing'", titleID).Scan(&s2Missing)
	if s1Grabbed != 3 || s2Missing != 3 {
		t.Fatalf("expected S01 still grabbed (3) and S02 reset to missing (3), got s1Grabbed=%d s2Missing=%d", s1Grabbed, s2Missing)
	}
}
