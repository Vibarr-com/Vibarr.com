package db

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"
)

// A reader that is still open (a backup copy, a slow list request) must not let a checkpoint
// keep the writer lock for the whole busy timeout: a progress save has to get through promptly.
func TestCheckpointBehindOpenReaderDoesNotStallWrites(t *testing.T) {
	m := openReadPoolTestManager(t)
	ctx := context.Background()

	put := func(key string) error {
		return m.WriteMain(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, upsertSchemaMeta, key, "x")
			return err
		})
	}
	if err := put("probe_before"); err != nil {
		t.Fatalf("seed write: %v", err)
	}

	reader, err := m.ReadMain().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatalf("begin reader: %v", err)
	}
	defer func() { _ = reader.Rollback() }()
	var n int
	if err := reader.QueryRowContext(ctx, "SELECT COUNT(*) FROM schema_meta").Scan(&n); err != nil {
		t.Fatalf("reader query: %v", err)
	}
	if err := put("probe_after"); err != nil {
		t.Fatalf("write past the reader: %v", err)
	}

	blob := make([]byte, 1<<20)
	for i := 0; fileSizeBytes(m.mainPath+"-wal") < walTruncateThreshold; i++ {
		if i > 64 {
			t.Fatalf("log did not reach %d bytes", walTruncateThreshold)
		}
		if err := m.WriteMain(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, upsertSchemaMeta, fmt.Sprintf("probe_blob_%d", i), string(blob))
			return err
		}); err != nil {
			t.Fatalf("grow log: %v", err)
		}
	}

	for _, c := range []struct {
		name string
		run  func()
	}{
		{"scheduled", func() { m.Maintain(ctx, time.Now()) }},
		{"manual", func() { m.CheckpointAndOptimize(ctx) }},
	} {
		name, run := c.name, c.run
		done := make(chan struct{})
		go func() { defer close(done); run() }()
		time.Sleep(50 * time.Millisecond)
		start := time.Now()
		if err := put("probe_during_" + name); err != nil {
			t.Fatalf("%s: write during checkpoint: %v", name, err)
		}
		if waited := time.Since(start); waited > 2*time.Second {
			t.Fatalf("%s: a write waited %s behind a checkpoint blocked by an open reader", name, waited)
		}
		<-done
	}
}
