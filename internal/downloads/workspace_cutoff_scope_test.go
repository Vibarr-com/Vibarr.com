package downloads_test

import (
	"context"
	"database/sql"
	"testing"
	"time"
)

// A grab stopped by the cutoff must hand its movie slot / episode back to "missing"; a target left
// "grabbed" is never searched again on the remaining protocol.
func TestCutoffReleasesGrabbedTargets(t *testing.T) {
	dbm, svc := openDLTestService(t)
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	var slotID, epID int64
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		var movieID, showID int64
		if err := tx.QueryRowContext(ctx, "INSERT INTO titles (media_type, title, year, created_at, updated_at) VALUES ('movie', 'Charade', 1963, ?, ?) RETURNING id", now, now).Scan(&movieID); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, "INSERT INTO slots (title_id, label, status, created_at, updated_at) VALUES (?, 'HD', 'grabbed', ?, ?) RETURNING id", movieID, now, now).Scan(&slotID); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, "INSERT INTO titles (media_type, title, year, created_at, updated_at) VALUES ('tv', 'Lab Show', 2020, ?, ?) RETURNING id", now, now).Scan(&showID); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, "INSERT INTO episodes (title_id, season_number, episode_number, name, status, created_at, updated_at) VALUES (?, 1, 1, '', 'grabbed', ?, ?) RETURNING id", showID, now, now).Scan(&epID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO downloads (title_id, slot_id, release_title, protocol, state, created_at, updated_at) VALUES (?, ?, 'Charade.1963.1080p', 'torrent', 'grabbed', ?, ?)", movieID, slotID, now, now); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO downloads (title_id, episode_id, release_title, protocol, state, created_at, updated_at) VALUES (?, ?, 'Lab.Show.S01E01.1080p', 'torrent', 'downloading', ?, ?)", showID, epID, now, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	res, err := svc.CutoffProtocols(ctx, []string{"torrent"})
	if err != nil || res.StoppedDownloads != 2 {
		t.Fatalf("cutoff: res=%+v err=%v", res, err)
	}
	var slotStatus, epStatus string
	_ = dbm.Main.QueryRow("SELECT status FROM slots WHERE id = ?", slotID).Scan(&slotStatus)
	_ = dbm.Main.QueryRow("SELECT status FROM episodes WHERE id = ?", epID).Scan(&epStatus)
	if slotStatus != "missing" || epStatus != "missing" {
		t.Fatalf("stopped grabs must release their targets: slot=%q episode=%q, want missing/missing", slotStatus, epStatus)
	}
}
