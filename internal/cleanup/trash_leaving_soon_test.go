package cleanup_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/cleanup"
	"github.com/vibarr/vibarr/internal/player"
)

func TestCleanupMoveToTrashAndRestore(t *testing.T) {
	dbm, svc, mediaDir, now := setupCleanupEnv(t)
	ctx := context.Background()
	old := now.AddDate(0, 0, -60).Format(time.RFC3339Nano)
	uA := seedUser(t, dbm, "owner1", "owner")

	rel := "Movies/Recoverable (2024)/Recoverable.1080p.mkv"
	tid, _ := seedMovieSlot(t, dbm, mediaDir, "Recoverable", rel, "1080p", "1080p-direct", 7101, false, old)
	seedWatch(t, dbm, uA, tid, rel, 5400, 5400, true, old)

	rule, err := svc.CreateRule(ctx, cleanup.CreateRuleInput{
		Name:                "Recoverable cleanup",
		MediaScope:          "movie",
		MinDaysSinceWatched: 30,
		RequireWatched:      boolPtr(true),
		Keep4K:              boolPtr(true),
		KeepLastCopy:        boolPtr(false),
	})
	if err != nil {
		t.Fatalf("CreateRule: %v", err)
	}
	if _, err := svc.UpdateRule(ctx, rule.ID, cleanup.UpdateRuleInput{DryRun: boolPtr(false), ConfirmLive: true}); err != nil {
		t.Fatalf("UpdateRule live: %v", err)
	}

	prev, _, err := svc.Preview(ctx, rule.ID, "manual", uA)
	if err != nil {
		t.Fatalf("Preview: %v", err)
	}
	app, err := svc.Apply(ctx, rule.ID, prev.ID, "manual", uA)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if app.Deleted != 1 {
		t.Fatalf("expected 1 deleted, got %+v", app)
	}

	origAbs := filepath.Join(mediaDir, filepath.FromSlash(rel))
	if _, err := os.Stat(origAbs); !os.IsNotExist(err) {
		t.Fatalf("original file should be moved out of library path")
	}

	trash, err := svc.ListTrash(ctx)
	if err != nil || len(trash) != 1 {
		t.Fatalf("expected 1 trash item, got %d err=%v", len(trash), err)
	}
	// Security: player.SafeResolve must refuse direct access to .vibarr-trash files.
	if _, err := player.SafeResolve(mediaDir, trash[0].TrashRelPath); err == nil {
		t.Fatalf("SafeResolve must reject .vibarr-trash paths")
	}

	restored, err := svc.RestoreTrashItem(ctx, trash[0].ID)
	if err != nil {
		t.Fatalf("RestoreTrashItem: %v", err)
	}
	if restored.RestoredAt == "" {
		t.Fatalf("expected RestoredAt populated")
	}
	if _, err := os.Stat(origAbs); err != nil {
		t.Fatalf("restored file missing at original path: %v", err)
	}

	var status, filePath string
	if err := dbm.Main.QueryRow("SELECT status, file_path FROM slots WHERE title_id = ?", tid).Scan(&status, &filePath); err != nil {
		t.Fatalf("query restored slot: %v", err)
	}
	if status != "available" || filePath != rel {
		t.Fatalf("expected slot restored to available (%s), got status=%q file_path=%q", rel, status, filePath)
	}

	remaining, err := svc.ListTrash(ctx)
	if err != nil || len(remaining) != 0 {
		t.Fatalf("expected empty trash after restore, got %d err=%v", len(remaining), err)
	}
}

func TestLeavingSoonGracePeriodAndOneClickKeep(t *testing.T) {
	dbm, svc, mediaDir, now := setupCleanupEnv(t)
	ctx := context.Background()
	curTime := now
	svc.SetClock(func() time.Time { return curTime })

	old := now.AddDate(0, 0, -60).Format(time.RFC3339Nano)
	uA := seedUser(t, dbm, "owner1", "owner")

	relKeep := "Movies/KeepMe (2023)/KeepMe.1080p.mkv"
	relDrop := "Movies/DropMe (2023)/DropMe.1080p.mkv"
	tidKeep, _ := seedMovieSlot(t, dbm, mediaDir, "KeepMe", relKeep, "1080p", "1080p-direct", 7201, false, old)
	tidDrop, _ := seedMovieSlot(t, dbm, mediaDir, "DropMe", relDrop, "1080p", "1080p-direct", 7202, false, old)
	seedWatch(t, dbm, uA, tidKeep, relKeep, 3600, 3600, true, old)
	seedWatch(t, dbm, uA, tidDrop, relDrop, 3600, 3600, true, old)

	rule, err := svc.CreateRule(ctx, cleanup.CreateRuleInput{
		Name:                "Grace cleanup",
		MediaScope:          "movie",
		MinDaysSinceWatched: 30,
		RequireWatched:      boolPtr(true),
		Keep4K:              boolPtr(true),
		KeepLastCopy:        boolPtr(false),
		GraceDays:           7,
	})
	if err != nil {
		t.Fatalf("CreateRule: %v", err)
	}
	if _, err := svc.UpdateRule(ctx, rule.ID, cleanup.UpdateRuleInput{DryRun: boolPtr(false), ConfirmLive: true}); err != nil {
		t.Fatalf("UpdateRule live: %v", err)
	}

	// Day 0: preview stages both into Leaving Soon, live apply holds both under grace period.
	prev1, _, err := svc.Preview(ctx, rule.ID, "manual", uA)
	if err != nil {
		t.Fatalf("Preview 1: %v", err)
	}
	app1, err := svc.Apply(ctx, rule.ID, prev1.ID, "manual", uA)
	if err != nil {
		t.Fatalf("Apply 1: %v", err)
	}
	if app1.Deleted != 0 || app1.Protected < 2 {
		t.Fatalf("expected 0 deleted during grace window, got %+v", app1)
	}

	leaving, err := svc.ListLeavingSoon(ctx, 0)
	if err != nil || len(leaving) != 2 {
		t.Fatalf("expected 2 leaving soon items, got %d err=%v", len(leaving), err)
	}

	// Click "Keep" on KeepMe -> pins it and removes it from Leaving Soon.
	var keepItemID int64
	for _, it := range leaving {
		if it.TitleID == tidKeep {
			keepItemID = it.ID
		}
	}
	if keepItemID == 0 {
		t.Fatalf("KeepMe not found in leaving soon")
	}
	if err := svc.KeepLeavingSoonItem(ctx, keepItemID, uA); err != nil {
		t.Fatalf("KeepLeavingSoonItem: %v", err)
	}

	// Advance clock 8 days past the 7-day grace window.
	curTime = now.AddDate(0, 0, 8)
	prev2, _, err := svc.Preview(ctx, rule.ID, "manual", uA)
	if err != nil {
		t.Fatalf("Preview 2: %v", err)
	}
	app2, err := svc.Apply(ctx, rule.ID, prev2.ID, "manual", uA)
	if err != nil {
		t.Fatalf("Apply 2: %v", err)
	}
	if app2.Deleted != 1 {
		t.Fatalf("expected only DropMe deleted after grace window, got %+v", app2)
	}
	if _, err := os.Stat(filepath.Join(mediaDir, filepath.FromSlash(relKeep))); err != nil {
		t.Fatalf("kept title should still exist on disk: %v", err)
	}
	if _, err := os.Stat(filepath.Join(mediaDir, filepath.FromSlash(relDrop))); !os.IsNotExist(err) {
		t.Fatalf("unkept title should have been moved to recycle bin")
	}

	// PurgeExpiredTrash after 8 more days permanently deletes the trashed DropMe file.
	curTime = curTime.AddDate(0, 0, 8)
	purged, freed, err := svc.PurgeExpiredTrash(ctx)
	if err != nil || purged != 1 || freed <= 0 {
		t.Fatalf("expected 1 expired trash item purged, got purged=%d freed=%d err=%v", purged, freed, err)
	}
}

func TestStorageSnapshotAndHistory(t *testing.T) {
	dbm, svc, mediaDir, now := setupCleanupEnv(t)
	ctx := context.Background()
	old := now.AddDate(0, 0, -5).Format(time.RFC3339Nano)
	seedMovieSlot(t, dbm, mediaDir, "Measured", "Movies/Measured.mkv", "1080p", "1080p-direct", 7301, false, old)
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO transcode_jobs (rel_path, preset_id, state, replace_original, size_before_bytes, size_after_bytes, created_at, updated_at)
			VALUES ('Movies/Measured.mkv', 'av1-balanced', 'completed', 1, 5000000, 2000000, ?, ?),
				('Movies/Copy.mkv', 'av1-balanced', 'completed', 0, 9000000, 1000000, ?, ?)`, old, old, old, old)
		return err
	})

	snap, err := svc.RecordStorageSnapshot(ctx)
	if err != nil {
		t.Fatalf("RecordStorageSnapshot: %v", err)
	}
	if snap.ConvertedSavedBytes != 3000000 || snap.LibraryBytes <= 0 {
		t.Fatalf("unexpected snapshot metrics: %+v", snap)
	}
	hist, err := svc.StorageHistory(ctx, 30)
	if err != nil || len(hist) != 1 {
		t.Fatalf("expected 1 storage history row, got %d err=%v", len(hist), err)
	}
}

func TestDryRunPreviewDoesNotStageLeavingSoonAndRestorePinsAndFailsOnCollision(t *testing.T) {
	dbm, svc, mediaDir, now := setupCleanupEnv(t)
	ctx := context.Background()
	old := now.AddDate(0, 0, -60).Format(time.RFC3339Nano)
	uA := seedUser(t, dbm, "owner1", "owner")

	rel := "Movies/SafeRestore (2024)/SafeRestore.1080p.mkv"
	tid, _ := seedMovieSlot(t, dbm, mediaDir, "SafeRestore", rel, "1080p", "1080p-direct", 7401, false, old)
	seedWatch(t, dbm, uA, tid, rel, 3600, 3600, true, old)

	// 1. Dry-run rule with GraceDays > 0 must NOT stage leaving-soon rows during Preview.
	rule, err := svc.CreateRule(ctx, cleanup.CreateRuleInput{
		Name:                "DryRun Grace",
		MediaScope:          "movie",
		MinDaysSinceWatched: 30,
		RequireWatched:      boolPtr(true),
		Keep4K:              boolPtr(true),
		KeepLastCopy:        boolPtr(false),
		GraceDays:           7,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Preview(ctx, rule.ID, "manual", uA); err != nil {
		t.Fatal(err)
	}
	leaving, err := svc.ListLeavingSoon(ctx, 0)
	if err != nil || len(leaving) != 0 {
		t.Fatalf("dry-run preview must not stage leaving-soon items, got %d err=%v", len(leaving), err)
	}

	// 2. Switch to live (GraceDays=0), trash the movie, restore it, and verify title is pinned.
	zero := 0
	if _, err := svc.UpdateRule(ctx, rule.ID, cleanup.UpdateRuleInput{DryRun: boolPtr(false), ConfirmLive: true, GraceDays: &zero}); err != nil {
		t.Fatal(err)
	}
	prev, _, err := svc.Preview(ctx, rule.ID, "manual", uA)
	if err != nil {
		t.Fatal(err)
	}
	if app, err := svc.Apply(ctx, rule.ID, prev.ID, "manual", uA); err != nil || app.Deleted != 1 {
		t.Fatalf("Apply = %+v err=%v", app, err)
	}
	trash, _ := svc.ListTrash(ctx)
	if len(trash) != 1 {
		t.Fatalf("expected 1 trash item, got %d", len(trash))
	}
	if _, err := svc.RestoreTrashItem(ctx, trash[0].ID); err != nil {
		t.Fatalf("RestoreTrashItem: %v", err)
	}
	var pinned int
	if err := dbm.Main.QueryRow("SELECT pinned FROM titles WHERE id = ?", tid).Scan(&pinned); err != nil || pinned != 1 {
		t.Fatalf("expected restored title to be pinned=1, got %d err=%v", pinned, err)
	}

	// 3. If a pruned slot was already replaced before restore, RestoreTrashItem must roll back the file move.
	rel2 := "Movies/Replaced (2024)/Replaced.1080p.mkv"
	tid2, _ := seedMovieSlot(t, dbm, mediaDir, "Replaced", rel2, "1080p", "1080p-direct", 7402, false, old)
	seedWatch(t, dbm, uA, tid2, rel2, 3600, 3600, true, old)
	prev2, _, err := svc.Preview(ctx, rule.ID, "manual", uA)
	if err != nil {
		t.Fatal(err)
	}
	if app, err := svc.Apply(ctx, rule.ID, prev2.ID, "manual", uA); err != nil || app.Deleted != 1 {
		t.Fatalf("Apply 2 = %+v err=%v", app, err)
	}
	trash2, _ := svc.ListTrash(ctx)
	if len(trash2) != 1 {
		t.Fatalf("expected 1 trash item, got %d", len(trash2))
	}
	// Simulate re-download marking the slot available at a new path before restore runs.
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE slots SET status = 'available', file_path = 'Movies/Replaced (2024)/Replaced.2160p.mkv' WHERE title_id = ?", tid2)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RestoreTrashItem(ctx, trash2[0].ID); err == nil {
		t.Fatalf("expected RestoreTrashItem to fail when no pruned slot remains")
	}
	origAbs2 := filepath.Join(mediaDir, filepath.FromSlash(rel2))
	if _, serr := os.Stat(origAbs2); !os.IsNotExist(serr) {
		t.Fatalf("expected rollback to remove file from original destination on restore failure")
	}
}
