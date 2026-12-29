package jobs

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func TestReclaimExpiredLeasesFailsExhaustedJobs(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	ctx := context.Background()
	q := NewQueue(dbm)

	// Enqueue two jobs: one with remaining attempts, one already at max_attempts (3).
	retryable, err := q.Enqueue(ctx, "test.retryable", nil, 1, "idem-retry")
	if err != nil {
		t.Fatal(err)
	}
	exhausted, err := q.Enqueue(ctx, "test.exhausted", nil, 1, "idem-exhausted")
	if err != nil {
		t.Fatal(err)
	}

	pastLease := time.Now().UTC().Add(-2 * time.Minute).Format(jobTimeFormat)
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE jobs SET state = 'running', attempts = 1, max_attempts = 3, lease_until = ? WHERE id = ?", pastLease, retryable.ID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "UPDATE jobs SET state = 'running', attempts = 3, max_attempts = 3, lease_until = ? WHERE id = ?", pastLease, exhausted.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	n, err := q.ReclaimExpiredLeases(ctx)
	if err != nil {
		t.Fatalf("ReclaimExpiredLeases: %v", err)
	}
	if n != 2 {
		t.Fatalf("expected 2 expired jobs handled, got %d", n)
	}

	var rState, eState string
	var eIdem, eErr sql.NullString
	if err := dbm.Main.QueryRowContext(ctx, "SELECT state FROM jobs WHERE id = ?", retryable.ID).Scan(&rState); err != nil {
		t.Fatal(err)
	}
	if err := dbm.Main.QueryRowContext(ctx, "SELECT state, idempotency_key, last_error FROM jobs WHERE id = ?", exhausted.ID).Scan(&eState, &eIdem, &eErr); err != nil {
		t.Fatal(err)
	}
	if rState != "queued" {
		t.Fatalf("expected retryable job to be re-queued, got %q", rState)
	}
	if eState != "failed" {
		t.Fatalf("expected exhausted expired job to transition to failed instead of looping forever, got %q", eState)
	}
	if eIdem.Valid {
		t.Fatalf("expected exhausted failed job to release idempotency_key, still %q", eIdem.String)
	}
	if !eErr.Valid || eErr.String == "" {
		t.Fatalf("expected exhausted failed job to record last_error")
	}
}
