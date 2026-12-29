package activity_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/activity"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
)

func TestTypeCountsUsesCoveringIndex(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	bus := events.NewBus(dbm)
	ctx := context.Background()
	for i := 0; i < 10; i++ {
		if _, err := bus.Publish(ctx, "movie.added", map[string]any{"n": i}, "movie", "1"); err != nil {
			t.Fatal(err)
		}
	}

	checkPlan := func(label, q string, args ...any) {
		t.Helper()
		rows, err := dbm.Activity.QueryContext(ctx, "EXPLAIN QUERY PLAN "+q, args...)
		if err != nil {
			t.Fatalf("EXPLAIN %s: %v", label, err)
		}
		defer rows.Close()
		var details []string
		for rows.Next() {
			var id, parent, notused int
			var detail string
			if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
				t.Fatal(err)
			}
			details = append(details, detail)
		}
		plan := strings.Join(details, " | ")
		if !strings.Contains(strings.ToUpper(plan), "COVERING INDEX") {
			t.Fatalf("%s did not use a covering index: %s", label, plan)
		}
	}

	checkPlan("all-time TypeCounts",
		"SELECT type, level, COUNT(*) FROM events GROUP BY type, level ORDER BY COUNT(*) DESC, type ASC")
	checkPlan("since TypeCounts",
		"SELECT type, level, COUNT(*) FROM events WHERE ts >= ? GROUP BY type, level ORDER BY COUNT(*) DESC, type ASC",
		time.Now().UTC().Add(-time.Hour).Format("2006-01-02T15:04:05.000000000Z"))

	svc := activity.NewService(dbm)
	counts, err := svc.TypeCounts(ctx, time.Time{})
	if err != nil {
		t.Fatalf("TypeCounts: %v", err)
	}
	if len(counts) != 1 || counts[0].Type != "movie.added" || counts[0].Level != "info" || counts[0].Count != 10 {
		t.Fatalf("unexpected TypeCounts: %+v", counts)
	}
}
