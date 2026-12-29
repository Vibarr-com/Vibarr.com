package downloads_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/downloads"
)

// Deleting a client must not leave its unfinished downloads active with no client: nothing would
// ever poll, import or fail them, their movie stays "grabbed" and they fill the active queue for ever.
func TestDeletingAClientEndsItsUnfinishedDownloads(t *testing.T) {
	dbm, svc := openDLTestService(t)
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339Nano)

	var movieID, slotID, clientID, otherClientID int64
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, "INSERT INTO titles (media_type, title, year, created_at, updated_at) VALUES ('movie', 'Charade', 1963, ?, ?) RETURNING id", now, now).Scan(&movieID); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, "INSERT INTO slots (title_id, label, status, created_at, updated_at) VALUES (?, 'HD', 'grabbed', ?, ?) RETURNING id", movieID, now, now).Scan(&slotID); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx,
			"INSERT INTO download_clients (name, kind, base_url, username, secret, category, enabled, created_at, updated_at) VALUES ('Provider-A', 'vibarr_usenet', 'nntps://a.example.invalid:563', '', 'k', 'vibarr', 1, ?, ?) RETURNING id",
			now, now).Scan(&clientID); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx,
			"INSERT INTO download_clients (name, kind, base_url, username, secret, category, enabled, created_at, updated_at) VALUES ('Provider-B', 'vibarr_usenet', 'nntps://b.example.invalid:563', '', 'k', 'vibarr', 1, ?, ?) RETURNING id",
			now, now).Scan(&otherClientID)
	}); err != nil {
		t.Fatal(err)
	}

	active, err := svc.CreateDownloadForTarget(ctx, downloads.DownloadTarget{TitleID: &movieID, SlotID: slotID}, "Charade.1963.1080p.BluRay", "torrent")
	if err != nil {
		t.Fatal(err)
	}
	done, err := svc.CreateDownloadForTarget(ctx, downloads.DownloadTarget{}, "Other.Release.2001.1080p", "torrent")
	if err != nil {
		t.Fatal(err)
	}
	queued, err := svc.CreateDownloadForTarget(ctx, downloads.DownloadTarget{}, "Queued.Release.2003.1080p", "torrent")
	if err != nil {
		t.Fatal(err)
	}
	finished, err := svc.CreateDownloadForTarget(ctx, downloads.DownloadTarget{}, "Finished.Release.2004.1080p", "torrent")
	if err != nil {
		t.Fatal(err)
	}
	elsewhere, err := svc.CreateDownloadForTarget(ctx, downloads.DownloadTarget{}, "Third.Release.2002.1080p", "torrent")
	if err != nil {
		t.Fatal(err)
	}
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE downloads SET client_id = ?, client_name = 'Provider-A', external_id = 'aa', dispatched = 1, state = 'downloading' WHERE id = ?", clientID, active.ID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE downloads SET client_id = ?, external_id = 'bb', dispatched = 1, state = 'imported' WHERE id = ?", clientID, done.ID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE downloads SET client_id = ?, external_id = 'dd', dispatched = 1, state = 'grabbed' WHERE id = ?", clientID, queued.ID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE downloads SET client_id = ?, external_id = 'ee', dispatched = 1, state = 'completed' WHERE id = ?", clientID, finished.ID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "UPDATE downloads SET client_id = ?, external_id = 'cc', dispatched = 1 WHERE id = ?", otherClientID, elsewhere.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if err := svc.DeleteClient(ctx, clientID); err != nil {
		t.Fatalf("DeleteClient: %v", err)
	}

	got, err := svc.GetDownload(ctx, active.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != "failed" || !strings.Contains(got.LastError, "removed") {
		t.Fatalf("unfinished download of a deleted client: state=%q error=%q; want failed with a reason", got.State, got.LastError)
	}
	if got.ClientName != "Provider-A" {
		t.Errorf("client name lost: %q", got.ClientName)
	}
	var slotStatus string
	_ = dbm.Main.QueryRow("SELECT status FROM slots WHERE id = ?", slotID).Scan(&slotStatus)
	if slotStatus != "missing" {
		t.Errorf("slot stayed %q after its client was deleted; want missing", slotStatus)
	}
	if d, _ := svc.GetDownload(ctx, queued.ID); d.State != "failed" {
		t.Errorf("queued download of a deleted client stayed %q; want failed", d.State)
	}
	if d, _ := svc.GetDownload(ctx, finished.ID); d.State != "completed" {
		t.Errorf("download the client had already finished changed to %q; want completed", d.State)
	}
	if d, _ := svc.GetDownload(ctx, done.ID); d.State != "imported" {
		t.Errorf("finished download changed to %q", d.State)
	}
	if d, _ := svc.GetDownload(ctx, elsewhere.ID); d.State != "grabbed" {
		t.Errorf("download on another client changed to %q", d.State)
	}
}

// Moving a download to failed by hand must hand its movie back, as every other failure path does.
func TestTransitionToFailedFreesTheGrabbedTarget(t *testing.T) {
	dbm, svc := openDLTestService(t)
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339Nano)

	var movieID, slotID int64
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, "INSERT INTO titles (media_type, title, year, created_at, updated_at) VALUES ('movie', 'Charade', 1963, ?, ?) RETURNING id", now, now).Scan(&movieID); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, "INSERT INTO slots (title_id, label, status, created_at, updated_at) VALUES (?, 'HD', 'grabbed', ?, ?) RETURNING id", movieID, now, now).Scan(&slotID)
	}); err != nil {
		t.Fatal(err)
	}
	dl, err := svc.CreateDownloadForTarget(ctx, downloads.DownloadTarget{TitleID: &movieID, SlotID: slotID}, "Charade.1963.1080p.BluRay", "torrent")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Transition(ctx, dl.ID, "failed"); err != nil {
		t.Fatalf("Transition: %v", err)
	}
	var slotStatus string
	_ = dbm.Main.QueryRow("SELECT status FROM slots WHERE id = ?", slotID).Scan(&slotStatus)
	if slotStatus != "missing" {
		t.Errorf("slot stayed %q after its download was failed by hand; want missing", slotStatus)
	}
}
