package downloads_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/downloads"
)

// Real download rows store NULL for the target column that does not apply (episode_id for a movie
// grab, slot_id for an episode grab). ReleaseGrabbedTargetsByExternalTx must still hand the target
// back to "missing". A failed scan of the NULL would leave the slot / episode of a job removed
// from the queue (by the user or by Queue Guard) "grabbed" forever.
func TestReleaseGrabbedTargetsByExternalHandlesNullTargetColumns(t *testing.T) {
	dbm, svc := openDLTestService(t)
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339Nano)

	var movieID, slotID, showID, epID, clientID int64
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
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
		return tx.QueryRowContext(ctx,
			"INSERT INTO download_clients (name, kind, base_url, username, secret, category, enabled, created_at, updated_at) VALUES ('Torrent', 'vibarr_torrent', 'vibarr://torrent', '', '', 'vibarr', 1, ?, ?) RETURNING id",
			now, now).Scan(&clientID)
	}); err != nil {
		t.Fatal(err)
	}

	// Create the rows the way a real grab does, so the unused target column is NULL.
	movieDL, err := svc.CreateDownloadForTarget(ctx, downloads.DownloadTarget{TitleID: &movieID, SlotID: slotID}, "Charade.1963.1080p.BluRay", "torrent")
	if err != nil {
		t.Fatal(err)
	}
	epDL, err := svc.CreateDownloadForTarget(ctx, downloads.DownloadTarget{TitleID: &showID, EpisodeID: epID}, "Lab.Show.S01E01.1080p.WEB", "torrent")
	if err != nil {
		t.Fatal(err)
	}
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE downloads SET client_id = ?, external_id = '1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a' WHERE id = ?", clientID, movieDL.ID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE downloads SET client_id = ?, external_id = '2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b' WHERE id = ?", clientID, epDL.ID); err != nil {
			return err
		}
		downloads.ReleaseGrabbedTargetsByExternalTx(ctx, tx, clientID, "1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a", "Removed from Download Manager", now)
		downloads.ReleaseGrabbedTargetsByExternalTx(ctx, tx, clientID, "2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b", "Removed from Download Manager", now)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	var slotStatus, epStatus string
	_ = dbm.Main.QueryRow("SELECT status FROM slots WHERE id = ?", slotID).Scan(&slotStatus)
	_ = dbm.Main.QueryRow("SELECT status FROM episodes WHERE id = ?", epID).Scan(&epStatus)
	if slotStatus != "missing" {
		t.Errorf("movie slot stayed %q after its download was removed; want missing", slotStatus)
	}
	if epStatus != "missing" {
		t.Errorf("episode stayed %q after its download was removed; want missing", epStatus)
	}
}
