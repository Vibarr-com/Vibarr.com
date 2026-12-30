package db

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
)

func TestNumberedMigrationsRecordLedgerSkipReRunAndDetectTamper(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "vibarr.db")
	actPath := filepath.Join(dir, "activity.db")

	m, err := Open(mainPath, actPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	ctx := context.Background()

	// All 3 databases must record baseline migration 0001 with non-empty checksum.
	for name, conn := range map[string]*sql.DB{"main": m.Main, "activity": m.Activity, "cache": m.Cache} {
		var cnt int
		var csum string
		if err := conn.QueryRowContext(ctx, "SELECT COUNT(*), COALESCE(MIN(checksum), '') FROM schema_migrations WHERE version = 1").Scan(&cnt, &csum); err != nil {
			t.Fatalf("%s schema_migrations query: %v", name, err)
		}
		if cnt != 1 || len(csum) != 64 {
			t.Fatalf("%s schema_migrations version 1 = count %d checksum %q, want 1 and 64-char sha256", name, cnt, csum)
		}
	}

	// Steady-state re-run must apply 0 migrations (no historical DDL or duplicate-column swallowing).
	applied, err := runNumberedMigrations(ctx, m.Main, "main")
	if err != nil || applied != 0 {
		t.Fatalf("steady-state runNumberedMigrations = applied %d err %v, want 0/nil", applied, err)
	}

	// Baseline requests table must include user_id directly (no baseline drift).
	var hasUserID int
	if err := m.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM pragma_table_info('requests') WHERE name = 'user_id'").Scan(&hasUserID); err != nil || hasUserID != 1 {
		t.Fatalf("requests.user_id missing from baseline schema: %d %v", hasUserID, err)
	}

	// Tampering with a recorded migration checksum must be rejected cleanly on next open.
	if err := m.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE schema_migrations SET checksum = 'deadbeef' WHERE version = 1")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	_ = m.Close()

	if _, err := Open(mainPath, actPath); !errors.Is(err, ErrMigrationChecksumMismatch) {
		t.Fatalf("re-Open after checksum tamper = %v, want ErrMigrationChecksumMismatch", err)
	}
}

// Two migration files with the same number would leave one of them unapplied
// or fail the upgrade, depending on the order they are read in.
func TestEveryMigrationNumberIsUsedOnce(t *testing.T) {
	for _, kind := range []string{"main", "activity", "cache"} {
		migs, err := loadEmbeddedMigrations(kind)
		if err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		seen := map[int]string{}
		for i, mg := range migs {
			if other, dup := seen[mg.Version]; dup {
				t.Fatalf("%s migrations %s and %s share number %d", kind, other, mg.Name, mg.Version)
			}
			seen[mg.Version] = mg.Name
			if mg.Version != i+1 {
				t.Fatalf("%s migration %s has number %d, want %d (no gaps)", kind, mg.Name, mg.Version, i+1)
			}
		}
	}
}
