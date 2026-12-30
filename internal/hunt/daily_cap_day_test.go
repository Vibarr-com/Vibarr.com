package hunt

import (
	"context"
	"database/sql"
	"testing"
	"time"
)

// The daily download cap counts from midnight in the time zone chosen in Settings, like quiet hours do.
func TestDailyCapDayStartsAtConfiguredMidnight(t *testing.T) {
	if _, err := time.LoadLocation("America/New_York"); err != nil {
		t.Skipf("time zone data not available: %v", err)
	}
	dbm, _, _, _, h := newTestEnv(t, &fakeSearcher{})
	ctx := context.Background()
	// 02:00 UTC on June 10 is 22:00 on June 9 in New York.
	now := time.Date(2026, 6, 10, 2, 0, 0, 0, time.UTC)
	h.SetClock(func() time.Time { return now })
	sameLocalDay := time.Date(2026, 6, 9, 20, 0, 0, 0, time.UTC).Format(time.RFC3339Nano)
	localDayBefore := time.Date(2026, 6, 9, 3, 0, 0, 0, time.UTC).Format(time.RFC3339Nano)
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'timezone', '\"America/New_York\"', ?) ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json", sameLocalDay); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx,
			`INSERT INTO downloads (release_title, protocol, state, size_bytes, created_at, updated_at) VALUES
			 ('Afternoon.A', 'usenet', 'imported', 5000000000, ?, ?),
			 ('Last.Night.B', 'usenet', 'imported', 8000000000, ?, ?)`,
			sameLocalDay, sameLocalDay, localDayBefore, localDayBefore,
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := h.todayGrabbedBytes(ctx); got != 5000000000 {
		t.Fatalf("todayGrabbedBytes = %d, want 5000000000 (only the download made since local midnight)", got)
	}
}
