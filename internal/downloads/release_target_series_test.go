package downloads_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/downloads"
)

func newGrabbedSeries(t *testing.T, ctx context.Context, write func(context.Context, func(*sql.Tx) error) error, name string) (titleID, s1e1 int64) {
	t.Helper()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if err := write(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx,
			"INSERT INTO titles (media_type, title, year, created_at, updated_at) VALUES ('tv', ?, 1959, ?, ?) RETURNING id",
			name, now, now,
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
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return titleID, s1e1
}

// A whole-series download that fails must not hand the episodes back while a second
// whole-series download for the same show is still running.
func TestReleaseGrabbedTargetsKeepsEpisodesOfAnotherActiveSeriesDownload(t *testing.T) {
	dbm, svc := openDLTestService(t)
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	titleID, _ := newGrabbedSeries(t, ctx, dbm.WriteMain, "One Step Beyond")

	failing, err := svc.CreateDownloadForTarget(ctx, downloads.DownloadTarget{TitleID: &titleID}, "One.Step.Beyond.Complete.Series.DVDRip-A", "usenet")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateDownloadForTarget(ctx, downloads.DownloadTarget{TitleID: &titleID}, "One.Step.Beyond.Complete.Series.DVDRip-B", "usenet"); err != nil {
		t.Fatal(err)
	}
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE downloads SET state = 'failed' WHERE id = ?", failing.ID); err != nil {
			return err
		}
		downloads.ReleaseGrabbedTargetsTx(ctx, tx, failing.ID, &titleID, 0, 0, now)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var grabbed int
	if err := dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM episodes WHERE title_id = ? AND status = 'grabbed'", titleID).Scan(&grabbed); err != nil {
		t.Fatal(err)
	}
	if grabbed != 3 {
		t.Fatalf("%d of 3 episodes still grabbed although another whole-series download is running", grabbed)
	}
}

func TestReleaseGrabbedTargetsSeasonPackKeepsEpisodesOfActiveSeriesDownload(t *testing.T) {
	dbm, svc := openDLTestService(t)
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	titleID, s1e1 := newGrabbedSeries(t, ctx, dbm.WriteMain, "One Step Beyond")

	pack, err := svc.CreateDownload(ctx, "One.Step.Beyond.S01.DVDRip-PACK", "usenet")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateDownloadForTarget(ctx, downloads.DownloadTarget{TitleID: &titleID}, "One.Step.Beyond.Complete.Series.DVDRip-B", "usenet"); err != nil {
		t.Fatal(err)
	}
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE downloads SET title_id = ?, episode_id = ?, state = 'failed' WHERE id = ?", titleID, s1e1, pack.ID); err != nil {
			return err
		}
		downloads.ReleaseGrabbedTargetsTx(ctx, tx, pack.ID, &titleID, 0, s1e1, now)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var grabbed int
	if err := dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM episodes WHERE title_id = ? AND episode_number > 1 AND status = 'grabbed'", titleID).Scan(&grabbed); err != nil {
		t.Fatal(err)
	}
	if grabbed != 2 {
		t.Fatalf("%d of 2 later episodes still grabbed although a whole-series download is running", grabbed)
	}
}

// A season pack found through one of its episodes is stored under that episode. While it runs, the
// end of another pack must not hand the season's episodes back to the search.
func TestReleaseGrabbedTargetsKeepsEpisodesOfAnotherRunningPack(t *testing.T) {
	dbm, svc := openDLTestService(t)
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	titleID, s1e1 := newGrabbedSeries(t, ctx, dbm.WriteMain, "One Step Beyond")
	var s1e2 int64
	if err := dbm.Main.QueryRowContext(ctx, "SELECT id FROM episodes WHERE title_id = ? AND episode_number = 2", titleID).Scan(&s1e2); err != nil {
		t.Fatal(err)
	}
	ended, err := svc.CreateDownloadForTarget(ctx, downloads.DownloadTarget{TitleID: &titleID, EpisodeID: s1e1}, "One.Step.Beyond.S01.DVDRip-A", "usenet")
	if err != nil {
		t.Fatal(err)
	}
	running, err := svc.CreateDownloadForTarget(ctx, downloads.DownloadTarget{TitleID: &titleID, EpisodeID: s1e2}, "One.Step.Beyond.S01.DVDRip-B", "usenet")
	if err != nil {
		t.Fatal(err)
	}
	statusOfThird := func() string {
		t.Helper()
		if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
			downloads.ReleaseGrabbedTargetsTx(ctx, tx, ended.ID, &titleID, 0, s1e1, now)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		var status string
		if err := dbm.Main.QueryRowContext(ctx, "SELECT status FROM episodes WHERE title_id = ? AND episode_number = 3", titleID).Scan(&status); err != nil {
			t.Fatal(err)
		}
		return status
	}
	if _, err := dbm.Main.ExecContext(ctx, "UPDATE downloads SET state = 'imported' WHERE id = ?", ended.ID); err != nil {
		t.Fatal(err)
	}
	if got := statusOfThird(); got != "grabbed" {
		t.Fatalf("episode 3 is %q while another pack of the season is still running", got)
	}
	// A running download of one single episode holds nothing else back.
	if _, err := dbm.Main.ExecContext(ctx, "UPDATE downloads SET release_title = 'One.Step.Beyond.S01E02.DVDRip-B' WHERE id = ?", running.ID); err != nil {
		t.Fatal(err)
	}
	if got := statusOfThird(); got != "missing" {
		t.Fatalf("episode 3 is %q although only episode 2 is still downloading", got)
	}
}
