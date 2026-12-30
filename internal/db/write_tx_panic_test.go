package db

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

// A panic inside a WriteMain closure (later recovered by a background lane guard) must not
// leave the single pooled connection stuck in an open transaction.
func TestWriteMainPanicRollsBackAndFreesConnection(t *testing.T) {
	dir := t.TempDir()
	m, err := Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer m.Close()
	ctx := context.Background()

	func() {
		defer func() { _ = recover() }()
		_ = m.WriteMain(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, "INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'c62_panic', '1', 'x')"); err != nil {
				t.Fatalf("insert: %v", err)
			}
			panic("bad record")
		})
	}()

	qctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var n int
	if err := m.Main.QueryRowContext(qctx, "SELECT COUNT(*) FROM settings WHERE key = 'c62_panic'").Scan(&n); err != nil {
		t.Fatalf("connection still held after panic: %v", err)
	}
	if n != 0 {
		t.Fatalf("panicked transaction must be rolled back, found %d rows", n)
	}
	if err := m.WriteMain(qctx, func(tx *sql.Tx) error { return nil }); err != nil {
		t.Fatalf("subsequent write failed: %v", err)
	}
}
