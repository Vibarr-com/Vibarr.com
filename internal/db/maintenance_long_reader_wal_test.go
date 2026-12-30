package db

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"
)

// A reader that stays open keeps the write-ahead log from being emptied; the first maintenance run
// after the reader is done empties it, so the log cannot stay large.
func TestMaintainEmptiesWALOnceALongReaderIsDone(t *testing.T) {
	m := openMaintenanceTestDB(t)
	if m.MainRO == nil {
		t.Skip("no separate read pool")
	}
	ctx := context.Background()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	reader, err := m.MainRO.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	readerOpen := true
	endReader := func() {
		if readerOpen {
			readerOpen = false
			_, _ = reader.ExecContext(ctx, "ROLLBACK")
			_ = reader.Close()
		}
	}
	defer endReader()
	if _, err := reader.ExecContext(ctx, "BEGIN"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := reader.QueryRowContext(ctx, "SELECT COUNT(*) FROM settings").Scan(&n); err != nil {
		t.Fatal(err)
	}

	payload := `"` + strings.Repeat("x", 1<<20) + `"`
	for i := 0; i < 24; i++ {
		if err := m.WriteMain(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx,
				"INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('wal_test', ?, ?, ?)",
				fmt.Sprintf("k%d", i), payload, now.Format(time.RFC3339))
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	walPath := m.mainPath + "-wal"
	if size := fileSizeBytes(walPath); size < walTruncateThreshold {
		t.Fatalf("log is %d bytes with a reader open, want at least %d for this test", size, walTruncateThreshold)
	}

	if rep := m.Maintain(ctx, now); rep.MainWALTruncated {
		t.Error("the log was reported emptied while a reader still needed it")
	}

	endReader()
	rep := m.Maintain(ctx, now)
	if !rep.MainWALTruncated {
		t.Error("the log was not emptied after the reader was done")
	}
	if size := fileSizeBytes(walPath); size != 0 {
		t.Errorf("log is %d bytes after maintenance, want 0", size)
	}
	if got := countRows(t, m, "SELECT COUNT(*) FROM settings WHERE namespace = 'wal_test'"); got != 24 {
		t.Errorf("rows after emptying the log = %d, want 24", got)
	}
}
