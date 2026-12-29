package calendar

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func TestCycle152CalendarUsesUTCForDefaultRangeAndToday(t *testing.T) {
	est := time.FixedZone("EST", -5*3600)
	// 2026-12-31 21:00 EST == 2027-01-01 02:00 UTC
	lateEST := time.Date(2026, 12, 31, 21, 0, 0, 0, est)

	start, end, err := ParseRange("", "", lateEST)
	if err != nil {
		t.Fatalf("ParseRange: %v", err)
	}
	// First of UTC month is 2027-01-01 -> -7d = 2026-12-25, +37d = 2027-02-07
	if start != "2026-12-25" || end != "2027-02-07" {
		t.Fatalf("expected UTC month default range 2026-12-25..2027-02-07, got %s..%s", start, end)
	}

	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	svc := NewService(dbm)
	svc.SetClock(func() time.Time { return lateEST })
	rng, err := svc.Range(context.Background(), "2026-12-25", "2027-01-05", KindAll, nil)
	if err != nil {
		t.Fatalf("Range: %v", err)
	}
	if rng.Today != "2027-01-01" {
		t.Fatalf("expected UTC Today=2027-01-01, got %q", rng.Today)
	}
}
