package activity

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
)

func TestActivityCSVFormulaAndFixedWidthTimestamps_Cycle139(t *testing.T) {
	// 1. sanitizeCSVCell neutralizes leading-whitespace formulas and newline prefixes.
	for _, bad := range []string{"=CMD|' /C calc'!A0", "  =SUM(A1:A2)", "\t+1", "\n@SUM(1,2)", " -2+3"} {
		out := sanitizeCSVCell(bad)
		if !strings.HasPrefix(out, "'") {
			t.Fatalf("sanitizeCSVCell(%q) = %q, want leading single-quote guard", bad, out)
		}
	}
	if out := sanitizeCSVCell("normal event text"); out != "normal event text" {
		t.Fatalf("sanitizeCSVCell mutated safe text: %q", out)
	}

	// 2. Events published by Bus use fixed-width 9-digit nanosecond UTC timestamps and filter/prune accurately.
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	bus := events.NewBus(dbm)
	svc := NewService(dbm)

	before := time.Now().UTC().Add(-time.Second)
	ev, err := bus.Publish(ctx, "movie.added", map[string]any{"title": "Dune"}, "movie", "1")
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if len(ev.TS) != len(eventTSFormat) {
		t.Fatalf("expected fixed-width timestamp (%d chars), got %q (%d chars)", len(eventTSFormat), ev.TS, len(ev.TS))
	}
	after := time.Now().UTC().Add(time.Second)

	page, err := svc.Search(ctx, Query{From: before, To: after})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(page.Items) != 1 || page.Items[0].ID != ev.ID {
		t.Fatalf("expected 1 event in [before, after], got %+v", page.Items)
	}

	pruned, err := svc.Prune(ctx, after, 0)
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if pruned != 1 {
		t.Fatalf("expected 1 event pruned, got %d", pruned)
	}
}
