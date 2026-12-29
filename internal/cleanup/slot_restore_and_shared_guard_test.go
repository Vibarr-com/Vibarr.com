package cleanup_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/cleanup"
)

func TestRestoreTrashReattachesOriginalMovieSlot(t *testing.T) {
	dbm, svc, mediaDir, now := setupCleanupEnv(t)
	ctx := context.Background()
	old := now.AddDate(0, 0, -60).Format(time.RFC3339Nano)
	uA := seedUser(t, dbm, "owner1", "owner")

	rel4K := "Movies/Dual Cut (2024)/Dual.Cut.2024.2160p.mkv"
	rel1080 := "Movies/Dual Cut (2024)/Dual.Cut.2024.1080p.mkv"
	for _, rel := range []string{rel4K, rel1080} {
		abs := filepath.Join(mediaDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(abs, make([]byte, 4096), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	var tid, slot4K, slot1080 int64
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx,
			"INSERT INTO titles (media_type, title, year, tmdb_id, created_at, updated_at) VALUES ('movie', 'Dual Cut', 2024, 9001, ?, ?) RETURNING id",
			old, old,
		).Scan(&tid); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx,
			"INSERT INTO slots (title_id, label, profile, status, file_path, file_size_bytes, measured_quality, created_at, updated_at) VALUES (?, '4K', '4k', 'available', ?, 4096, '2160p', ?, ?) RETURNING id",
			tid, rel4K, old, old,
		).Scan(&slot4K); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx,
			"INSERT INTO slots (title_id, label, profile, status, file_path, file_size_bytes, measured_quality, created_at, updated_at) VALUES (?, '1080p', '1080p', 'available', ?, 4096, '1080p', ?, ?) RETURNING id",
			tid, rel1080, old, old,
		).Scan(&slot1080)
	}); err != nil {
		t.Fatal(err)
	}
	seedWatch(t, dbm, uA, tid, rel4K, 3600, 3600, true, old)
	seedWatch(t, dbm, uA, tid, rel1080, 3600, 3600, true, old)

	rule, err := svc.CreateRule(ctx, cleanup.CreateRuleInput{
		Name:                "Prune both slots",
		MediaScope:          "movie",
		MinDaysSinceWatched: 30,
		RequireWatched:      boolPtr(true),
		Keep4K:              boolPtr(false),
		KeepLastCopy:        boolPtr(false),
	})
	if err != nil {
		t.Fatalf("CreateRule: %v", err)
	}
	if _, err := svc.UpdateRule(ctx, rule.ID, cleanup.UpdateRuleInput{DryRun: boolPtr(false), ConfirmLive: true}); err != nil {
		t.Fatalf("UpdateRule: %v", err)
	}
	prev, _, err := svc.Preview(ctx, rule.ID, "manual", uA)
	if err != nil {
		t.Fatalf("Preview: %v", err)
	}
	run, err := svc.Apply(ctx, rule.ID, prev.ID, "manual", uA)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if run.Deleted != 2 {
		t.Fatalf("expected 2 deleted slots, got %d", run.Deleted)
	}

	trash, err := svc.ListTrash(ctx)
	if err != nil {
		t.Fatalf("ListTrash: %v", err)
	}
	var trash1080 int64
	for _, it := range trash {
		if it.OriginalRelPath == rel1080 {
			trash1080 = it.ID
			if it.SlotID != slot1080 {
				t.Fatalf("trash item slot_id = %d, want %d", it.SlotID, slot1080)
			}
		}
	}
	if trash1080 == 0 {
		t.Fatalf("missing trash item for %s: %+v", rel1080, trash)
	}

	// Restore the 1080p file while slot 1 (4K) is still pruned.
	if _, err := svc.RestoreTrashItem(ctx, trash1080); err != nil {
		t.Fatalf("RestoreTrashItem: %v", err)
	}

	var status4K, path4K, status1080, path1080 string
	if err := dbm.ReadMain().QueryRowContext(ctx, "SELECT status, file_path FROM slots WHERE id = ?", slot4K).Scan(&status4K, &path4K); err != nil {
		t.Fatal(err)
	}
	if err := dbm.ReadMain().QueryRowContext(ctx, "SELECT status, file_path FROM slots WHERE id = ?", slot1080).Scan(&status1080, &path1080); err != nil {
		t.Fatal(err)
	}
	if status4K != "pruned" || path4K != "" {
		t.Fatalf("4K slot should remain pruned, got status=%q path=%q", status4K, path4K)
	}
	if status1080 != "available" || path1080 != rel1080 {
		t.Fatalf("1080p slot should be restored with %q, got status=%q path=%q", rel1080, status1080, path1080)
	}
}

func TestApplySharedFileRefusedWhenSiblingUpdatedMidRun(t *testing.T) {
	dbm, svc, mediaDir, now := setupCleanupEnv(t)
	ctx := context.Background()
	old := now.AddDate(0, 0, -60).Format(time.RFC3339Nano)
	uA := seedUser(t, dbm, "owner1", "owner")

	rel := "TV/Double Ep Show/Season 01/Double.Ep.Show.S01E01-E02.mkv"
	abs := filepath.Join(mediaDir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}

	var tid, ep1, ep2 int64
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx,
			"INSERT INTO titles (media_type, title, year, tmdb_id, created_at, updated_at) VALUES ('tv', 'Double Ep Show', 2024, 9002, ?, ?) RETURNING id",
			old, old,
		).Scan(&tid); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx,
			"INSERT INTO episodes (title_id, season_number, episode_number, status, file_path, file_size_bytes, measured_quality, created_at, updated_at) VALUES (?, 1, 1, 'available', ?, 4096, '1080p', ?, ?) RETURNING id",
			tid, rel, old, old,
		).Scan(&ep1); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx,
			"INSERT INTO episodes (title_id, season_number, episode_number, status, file_path, file_size_bytes, measured_quality, created_at, updated_at) VALUES (?, 1, 2, 'available', ?, 4096, '1080p', ?, ?) RETURNING id",
			tid, rel, old, old,
		).Scan(&ep2)
	}); err != nil {
		t.Fatal(err)
	}
	seedWatch(t, dbm, uA, tid, rel, 2400, 2400, true, old)

	rule, err := svc.CreateRule(ctx, cleanup.CreateRuleInput{
		Name:                "Prune watched TV",
		MediaScope:          "tv",
		MinDaysSinceWatched: 30,
		RequireWatched:      boolPtr(true),
		Keep4K:              boolPtr(false),
		KeepLastCopy:        boolPtr(false),
	})
	if err != nil {
		t.Fatalf("CreateRule: %v", err)
	}
	if _, err := svc.UpdateRule(ctx, rule.ID, cleanup.UpdateRuleInput{DryRun: boolPtr(false), ConfirmLive: true}); err != nil {
		t.Fatalf("UpdateRule: %v", err)
	}
	prev, _, err := svc.Preview(ctx, rule.ID, "manual", uA)
	if err != nil {
		t.Fatalf("Preview: %v", err)
	}
	if prev.Candidates != 2 {
		t.Fatalf("expected 2 preview candidates, got %d", prev.Candidates)
	}

	// Simulate episode 2 being updated/re-imported just before Apply runs so it is no longer safe to prune.
	freshNow := now.Format(time.RFC3339Nano)
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE episodes SET updated_at = ? WHERE id = ?", freshNow, ep2)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	run, err := svc.Apply(ctx, rule.ID, prev.ID, "manual", uA)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if run.Deleted != 0 {
		t.Fatalf("expected 0 deleted when sibling row is unsafe, got %d", run.Deleted)
	}
	if _, err := os.Stat(abs); err != nil {
		t.Fatalf("shared file must still exist on disk: %v", err)
	}
	for _, id := range []int64{ep1, ep2} {
		var status string
		if err := dbm.ReadMain().QueryRowContext(ctx, "SELECT status FROM episodes WHERE id = ?", id).Scan(&status); err != nil {
			t.Fatal(err)
		}
		if status != "available" {
			t.Fatalf("episode %d status = %q, want available", id, status)
		}
	}
}
