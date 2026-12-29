package activity_test

import (
	"bytes"
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/activity"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
)

func openTestActivity(t *testing.T) (*db.Manager, *events.Bus, *activity.Service) {
	t.Helper()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	return dbm, events.NewBus(dbm), activity.NewService(dbm)
}

func TestSearchKeysetPaginationAndFilters(t *testing.T) {
	_, bus, svc := openTestActivity(t)
	ctx := context.Background()

	// Seed 130 events -> pages of 50, 50, 30 with zero overlap and NextBeforeID == 0 at end
	for i := 0; i < 130; i++ {
		et := "movie.added"
		if i%10 == 0 {
			et = "job.failed"
		} else if i%7 == 0 {
			et = "vpn.kill_switch_blocked"
		}
		if _, err := bus.Publish(ctx, et, map[string]any{"idx": i}, "movie", "m1"); err != nil {
			t.Fatal(err)
		}
	}

	seen := map[int64]bool{}
	var before int64
	sizes := []int{}
	for {
		p, err := svc.Search(ctx, activity.Query{BeforeID: before, Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		sizes = append(sizes, len(p.Items))
		for _, it := range p.Items {
			if seen[it.ID] {
				t.Fatalf("duplicate ID %d across keyset pages", it.ID)
			}
			seen[it.ID] = true
		}
		if p.NextBeforeID == 0 {
			break
		}
		before = p.NextBeforeID
	}
	if len(sizes) != 3 || sizes[0] != 50 || sizes[1] != 50 || sizes[2] != 30 || len(seen) != 130 {
		t.Fatalf("unexpected page sizes %v total=%d", sizes, len(seen))
	}

	// Level & type_prefix filters
	errs, err := svc.Search(ctx, activity.Query{Level: "error", Limit: 100})
	if err != nil || len(errs.Items) != 13 {
		t.Fatalf("expected 13 error events, got %d err=%v", len(errs.Items), err)
	}
	warns, err := svc.Search(ctx, activity.Query{TypePrefix: "vpn.", Limit: 100})
	if err != nil || len(warns.Items) == 0 {
		t.Fatalf("expected vpn.* events, got %d err=%v", len(warns.Items), err)
	}
	for _, it := range warns.Items {
		if it.Level != "warn" {
			t.Fatalf("expected warn level for %s, got %s", it.Type, it.Level)
		}
	}
}

func TestSearchQEscapesWildcards(t *testing.T) {
	_, bus, svc := openTestActivity(t)
	ctx := context.Background()
	_, _ = bus.Publish(ctx, "system.note", map[string]any{"msg": "plain text"}, "sys", "1")
	_, _ = bus.Publish(ctx, "system.note", map[string]any{"msg": "100% done"}, "sys", "2")

	p, err := svc.Search(ctx, activity.Query{Q: "%", Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Items) != 1 || p.Items[0].Entity["id"] != "2" {
		t.Fatalf("q='%%' should match only literal percent, got %+v", p.Items)
	}
}

func TestExportCSVFormulaGuardAndRowCap(t *testing.T) {
	_, bus, svc := openTestActivity(t)
	ctx := context.Background()
	_, _ = bus.Publish(ctx, "movie.added", map[string]any{"title": `=HYPERLINK("http://evil","click")`}, "movie", "=1+1")
	_, _ = bus.Publish(ctx, "movie.added", map[string]any{"title": "Normal"}, "movie", "2")
	_, _ = bus.Publish(ctx, "movie.added", map[string]any{"title": "Third"}, "movie", "3")

	var buf bytes.Buffer
	n, err := svc.Export(ctx, activity.Query{}, &buf, "csv", 2)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("expected row cap 2, got %d", n)
	}

	var all bytes.Buffer
	_, err = svc.Export(ctx, activity.Query{}, &all, "csv", 10)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(all.String(), "'=1+1") {
		t.Fatalf("expected CSV formula prefix guard on '=1+1', got:\n%s", all.String())
	}
}

func TestPruneByAgeAndCapAndLevelBackfill(t *testing.T) {
	dir := t.TempDir()
	actPath := filepath.Join(dir, "activity.db")

	// Simulate an older activity.db without the level column
	raw, err := sql.Open("sqlite", actPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = raw.Exec(`CREATE TABLE events (id INTEGER PRIMARY KEY AUTOINCREMENT, type TEXT NOT NULL, v INTEGER NOT NULL DEFAULT 1, ts TEXT NOT NULL, entity_kind TEXT, entity_id TEXT, data_json TEXT NOT NULL DEFAULT '{}')`)
	if err != nil {
		t.Fatal(err)
	}
	oldTS := time.Now().UTC().Add(-100 * 24 * time.Hour).Format(time.RFC3339Nano)
	nowTS := time.Now().UTC().Format(time.RFC3339Nano)
	_, _ = raw.Exec(`INSERT INTO events (type, ts, data_json) VALUES ('transcode.failed', ?, '{}'), ('system.low_disk_brake', ?, '{}'), ('movie.added', ?, '{}')`, oldTS, nowTS, nowTS)
	_ = raw.Close()

	// Reopen via db.Open -> must add level column and backfill!
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), actPath)
	if err != nil {
		t.Fatalf("db.Open migration: %v", err)
	}
	defer dbm.Close()

	svc := activity.NewService(dbm)
	ctx := context.Background()
	p, err := svc.Search(ctx, activity.Query{Limit: 10})
	if err != nil || len(p.Items) != 3 {
		t.Fatalf("search after migration: len=%d err=%v", len(p.Items), err)
	}
	levels := map[string]string{}
	for _, it := range p.Items {
		levels[it.Type] = it.Level
	}
	if levels["transcode.failed"] != "error" || levels["system.low_disk_brake"] != "warn" || levels["movie.added"] != "info" {
		t.Fatalf("backfill mismatch: %+v", levels)
	}

	// Prune older than 30 days -> removes the 1 old event; maxRows=1 -> keeps only 1 newest
	deleted, err := svc.Prune(ctx, time.Now().UTC().Add(-30*24*time.Hour), 1)
	if err != nil || deleted != 2 {
		t.Fatalf("expected 2 pruned rows, got %d err=%v", deleted, err)
	}
	rem, _ := svc.Search(ctx, activity.Query{Limit: 10})
	if len(rem.Items) != 1 {
		t.Fatalf("expected 1 remaining event, got %d", len(rem.Items))
	}
}
