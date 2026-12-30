package downloads_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/downloads"
)

func TestReleaseGrabbedTargetsReleasesSeasonPackWithEpisodeID(t *testing.T) {
	dbm, svc := openDLTestService(t)
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339Nano)

	var titleID, s1e1, s2e1 int64
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx,
			"INSERT INTO titles (media_type, title, year, created_at, updated_at) VALUES ('tv', 'Severance', 2022, ?, ?) RETURNING id",
			now, now,
		).Scan(&titleID); err != nil {
			return err
		}
		for ep := 1; ep <= 3; ep++ {
			var id int64
			if err := tx.QueryRowContext(ctx,
				"INSERT INTO episodes (title_id, season_number, episode_number, name, status, created_at, updated_at) VALUES (?, 1, ?, '', 'grabbed', ?, ?) RETURNING id",
				titleID, ep, now, now,
			).Scan(&id); err != nil {
				return err
			}
			if ep == 1 {
				s1e1 = id
			}
		}
		return tx.QueryRowContext(ctx,
			"INSERT INTO episodes (title_id, season_number, episode_number, name, status, created_at, updated_at) VALUES (?, 2, 1, '', 'grabbed', ?, ?) RETURNING id",
			titleID, now, now,
		).Scan(&s2e1)
	}); err != nil {
		t.Fatal(err)
	}

	dl, err := svc.CreateDownload(ctx, "Severance.S01.1080p.WEB-DL-PACK", "usenet")
	if err != nil {
		t.Fatal(err)
	}
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE downloads SET title_id = ?, episode_id = ? WHERE id = ?", titleID, s1e1, dl.ID); err != nil {
			return err
		}
		downloads.ReleaseGrabbedTargetsTx(ctx, tx, dl.ID, &titleID, 0, s1e1, now)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// All 3 Season 1 episodes must return to 'missing', while Season 2 E01 stays 'grabbed'.
	var s1Missing int
	if err := dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM episodes WHERE title_id = ? AND season_number = 1 AND status = 'missing'", titleID).Scan(&s1Missing); err != nil {
		t.Fatal(err)
	}
	if s1Missing != 3 {
		t.Fatalf("expected all 3 Season 1 episodes released to missing, got %d", s1Missing)
	}
	var s2Status string
	if err := dbm.Main.QueryRowContext(ctx, "SELECT status FROM episodes WHERE id = ?", s2e1).Scan(&s2Status); err != nil {
		t.Fatal(err)
	}
	if s2Status != "grabbed" {
		t.Fatalf("Season 2 episode should remain grabbed, got %q", s2Status)
	}
}
