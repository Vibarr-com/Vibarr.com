package db

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

func TestMainReadPoolServesConcurrentReadsAndEnforcesReadOnly(t *testing.T) {
	dir := t.TempDir()
	m, err := Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer m.Close()

	ctx := context.Background()
	if m.MainRO == nil {
		t.Fatalf("expected non-nil MainRO pool")
	}

	// MainRO must enforce query_only=1 (refuse any write).
	if _, err := m.ReadMain().ExecContext(ctx, "INSERT INTO schema_meta (key, value) VALUES ('ro_test', '1')"); err == nil {
		t.Fatalf("expected MainRO write to fail under query_only=1")
	}

	// Seed a row, then hold a write transaction on Main while reading concurrently via MainRO.
	if err := m.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO schema_meta (key, value) VALUES ('pool_probe', 'ok')")
		return err
	}); err != nil {
		t.Fatal(err)
	}

	errCh := make(chan error, 1)
	if err := m.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO schema_meta (key, value) VALUES ('uncommitted_probe', 'pending')")
		if err != nil {
			return err
		}
		go func() {
			var v string
			errCh <- m.ReadMain().QueryRowContext(ctx, "SELECT value FROM schema_meta WHERE key = 'pool_probe'").Scan(&v)
		}()
		return <-errCh
	}); err != nil {
		t.Fatalf("concurrent read via MainRO while WriteMain held lock failed: %v", err)
	}

	stats := m.DBStats(ctx)
	if stats.MainWriteCount < 2 {
		t.Fatalf("MainWriteCount = %d, want >= 2", stats.MainWriteCount)
	}
}
