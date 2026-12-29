package scheduler

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func TestVerifiedBackupRetentionAndIntervalHours(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	fixedNow := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	eng := New(dbm, nil, time.UTC)
	eng.SetClock(func() time.Time { return fixedNow })

	if err := eng.SeedDefaults(ctx); err != nil {
		t.Fatalf("SeedDefaults: %v", err)
	}

	list, err := eng.List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	var bk *Schedule
	for i := range list {
		if list[i].Task == "verified_backup" {
			bk = &list[i]
			break
		}
	}
	if bk == nil {
		t.Fatal("verified_backup schedule missing")
	}
	if kl, ok := payloadPositiveInt(bk.Payload, "keep_last"); !ok || kl != 7 {
		t.Fatalf("expected default keep_last=7, got %v", bk.Payload)
	}
	if ih, ok := payloadPositiveInt(bk.Payload, "interval_hours"); !ok || ih != 24 {
		t.Fatalf("expected default interval_hours=24, got %v", bk.Payload)
	}

	// Updating interval_hours to 12 and keep_last to 10 computes next_run_at = now + 12h.
	updated, err := eng.Update(ctx, bk.ID, UpdateInput{
		Payload: map[string]any{"keep_last": 10, "interval_hours": 12},
	})
	if err != nil {
		t.Fatalf("Update valid backup policy: %v", err)
	}
	wantNext := fixedNow.Add(12 * time.Hour).Format(time.RFC3339)
	if updated.NextRunAt != wantNext {
		t.Fatalf("NextRunAt = %q, want %q", updated.NextRunAt, wantNext)
	}

	// Recomputing calendar schedules after a timezone change must honor interval_hours payload.
	loc, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatal(err)
	}
	eng.SetLocation(loc)
	if err := eng.RecomputeCalendarSchedules(ctx); err != nil {
		t.Fatalf("RecomputeCalendarSchedules: %v", err)
	}
	recomputed, err := eng.Get(ctx, bk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if recomputed.NextRunAt != wantNext {
		t.Fatalf("RecomputeCalendarSchedules ignored interval_hours: got %q, want %q", recomputed.NextRunAt, wantNext)
	}

	// Reject out-of-range keep_last and interval_hours.
	if _, err := eng.Update(ctx, bk.ID, UpdateInput{Payload: map[string]any{"keep_last": 0}}); err == nil {
		t.Fatal("expected error for keep_last=0")
	}
	if _, err := eng.Update(ctx, bk.ID, UpdateInput{Payload: map[string]any{"keep_last": 101}}); err == nil {
		t.Fatal("expected error for keep_last=101")
	}
	if _, err := eng.Update(ctx, bk.ID, UpdateInput{Payload: map[string]any{"interval_hours": 0}}); err == nil {
		t.Fatal("expected error for interval_hours=0")
	}
	if _, err := eng.Update(ctx, bk.ID, UpdateInput{Payload: map[string]any{"interval_hours": 721}}); err == nil {
		t.Fatal("expected error for interval_hours=721")
	}
}
