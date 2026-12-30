package cleanup_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/cleanup"
	"github.com/vibarr/vibarr/internal/db"
)

func liveGraceRule(t *testing.T, svc *cleanup.Service, scope string) cleanup.Rule {
	t.Helper()
	rule, err := svc.CreateRule(context.Background(), cleanup.CreateRuleInput{
		Name:                "Seven days of notice",
		MediaScope:          scope,
		MinDaysSinceWatched: 30,
		RequireWatched:      boolPtr(true),
		KeepLastCopy:        boolPtr(false),
		GraceDays:           7,
	})
	if err != nil {
		t.Fatalf("CreateRule: %v", err)
	}
	if _, err := svc.UpdateRule(context.Background(), rule.ID, cleanup.UpdateRuleInput{DryRun: boolPtr(false), ConfirmLive: true}); err != nil {
		t.Fatalf("UpdateRule: %v", err)
	}
	return rule
}

func previewAndApply(t *testing.T, svc *cleanup.Service, ruleID int64) cleanup.Run {
	t.Helper()
	prev, _, err := svc.Preview(context.Background(), ruleID, "manual", 0)
	if err != nil {
		t.Fatalf("Preview: %v", err)
	}
	app, err := svc.Apply(context.Background(), ruleID, prev.ID, "manual", 0)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	return app
}

func setWatchedAt(t *testing.T, dbm *db.Manager, titleID int64, at time.Time) {
	t.Helper()
	if err := dbm.WriteMain(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE watch_progress SET updated_at = ? WHERE title_id = ?", at.Format(time.RFC3339Nano), titleID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestLeavingSoonNoticeStartsAgainAfterTheTitleWasWatched(t *testing.T) {
	dbm, svc, mediaDir, now := setupCleanupEnv(t)
	ctx := context.Background()
	day := func(n int) { svc.SetClock(func() time.Time { return now.AddDate(0, 0, n) }) }
	old := now.AddDate(0, 0, -60).Format(time.RFC3339Nano)
	user := seedUser(t, dbm, "owner1", "owner")
	rel := "Movies/Again (2023)/Again.mkv"
	tid, _ := seedMovieSlot(t, dbm, mediaDir, "Again", rel, "1080p", "1080p-direct", 7901, false, old)
	seedWatch(t, dbm, user, tid, rel, 3600, 3600, true, old)
	rule := liveGraceRule(t, svc, "movie")

	previewAndApply(t, svc, rule.ID)
	if list, _ := svc.ListLeavingSoon(ctx, 0); len(list) != 1 {
		t.Fatalf("day 0: %d titles listed, want 1", len(list))
	}

	setWatchedAt(t, dbm, tid, now.AddDate(0, 0, 1))
	day(10)
	previewAndApply(t, svc, rule.ID)
	if list, _ := svc.ListLeavingSoon(ctx, 0); len(list) != 0 {
		t.Errorf("day 10: a title the rule protects again is still listed as leaving on %s", list[0].DeleteAfterAt)
	}

	day(40)
	if run := previewAndApply(t, svc, rule.ID); run.Deleted != 0 {
		t.Fatalf("day 40: the file was removed without a new notice")
	}
	day(48)
	if run := previewAndApply(t, svc, rule.ID); run.Deleted != 1 {
		t.Fatalf("day 48: %d files removed after the new notice ended, want 1", run.Deleted)
	}
	if _, err := os.Stat(filepath.Join(mediaDir, filepath.FromSlash(rel))); !os.IsNotExist(err) {
		t.Fatalf("the file is still in the library: %v", err)
	}
}

func TestLeavingSoonNoticeOfADoubleEpisodeFileRunsOut(t *testing.T) {
	dbm, svc, mediaDir, now := setupCleanupEnv(t)
	ctx := context.Background()
	old := now.AddDate(0, 0, -60).Format(time.RFC3339Nano)
	user := seedUser(t, dbm, "owner1", "owner")
	rel := "TV/Pair/Pair - S01E01-E02.mkv"
	writeFileAt(t, filepath.Join(mediaDir, filepath.FromSlash(rel)))
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		var tid int64
		if err := tx.QueryRow("INSERT INTO titles (media_type, tmdb_id, title, year, created_at, updated_at) VALUES ('tv', 5002, 'Pair', 2024, ?, ?) RETURNING id", old, old).Scan(&tid); err != nil {
			return err
		}
		for n := 1; n <= 2; n++ {
			var ep int64
			if err := tx.QueryRow("INSERT INTO episodes (title_id, season_number, episode_number, status, file_path, file_size_bytes, created_at, updated_at) VALUES (?, 1, ?, 'available', ?, 16, ?, ?) RETURNING id", tid, n, rel, old, old).Scan(&ep); err != nil {
				return err
			}
			if _, err := tx.Exec("INSERT INTO watch_progress (user_id, rel_path, title_id, episode_id, media_type, position_s, duration_s, completed, updated_at) VALUES (?, ?, ?, ?, 'tv', 2400, 2400, 1, ?)",
				user, "pair:"+string(rune('0'+n)), tid, ep, old); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	rule := liveGraceRule(t, svc, "tv")

	for _, day := range []int{0, 3, 6} {
		svc.SetClock(func() time.Time { return now.AddDate(0, 0, day) })
		if run := previewAndApply(t, svc, rule.ID); run.Deleted != 0 {
			t.Fatalf("day %d: the file was removed before its notice ended", day)
		}
		want := now.AddDate(0, 0, 7).Format(time.RFC3339)
		if list, _ := svc.ListLeavingSoon(ctx, 0); len(list) != 1 || list[0].DeleteAfterAt != want {
			t.Errorf("day %d: list = %+v, want one entry leaving on %s", day, list, want)
		}
	}

	svc.SetClock(func() time.Time { return now.AddDate(0, 0, 8) })
	if run := previewAndApply(t, svc, rule.ID); run.Deleted != 2 {
		t.Fatalf("day 8: %d episodes removed after the notice ended, want 2", run.Deleted)
	}
	if _, err := os.Stat(filepath.Join(mediaDir, filepath.FromSlash(rel))); !os.IsNotExist(err) {
		t.Fatalf("the file is still in the library: %v", err)
	}
	if list, _ := svc.ListLeavingSoon(ctx, 0); len(list) != 0 {
		t.Fatalf("a removed file is still listed: %+v", list)
	}
}

func TestLeavingSoonNoticeOfTwoMovieVersionsOnOneFileRunsOut(t *testing.T) {
	dbm, svc, mediaDir, now := setupCleanupEnv(t)
	old := now.AddDate(0, 0, -60).Format(time.RFC3339Nano)
	user := seedUser(t, dbm, "owner1", "owner")
	rel := "Movies/Both (2023)/Both.mkv"
	tid, _ := seedMovieSlot(t, dbm, mediaDir, "Both", rel, "1080p", "1080p-direct", 7902, false, old)
	if err := dbm.WriteMain(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO slots (title_id, label, profile, status, file_path, file_size_bytes, created_at, updated_at) VALUES (?, '1080p Remux', '1080p-remux', 'available', ?, 16, ?, ?)", tid, rel, old, old)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	seedWatch(t, dbm, user, tid, rel, 3600, 3600, true, old)
	rule := liveGraceRule(t, svc, "movie")

	for _, day := range []int{0, 3, 6} {
		svc.SetClock(func() time.Time { return now.AddDate(0, 0, day) })
		if run := previewAndApply(t, svc, rule.ID); run.Deleted != 0 {
			t.Fatalf("day %d: the file was removed before its notice ended", day)
		}
	}
	svc.SetClock(func() time.Time { return now.AddDate(0, 0, 8) })
	if run := previewAndApply(t, svc, rule.ID); run.Deleted != 2 {
		t.Fatalf("day 8: %d versions removed after the notice ended, want 2", run.Deleted)
	}
}
