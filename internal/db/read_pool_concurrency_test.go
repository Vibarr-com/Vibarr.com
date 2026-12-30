package db

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func openReadPoolTestManager(t *testing.T) *Manager {
	t.Helper()
	dir := t.TempDir()
	m, err := Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	return m
}

func countProbeRows(ctx context.Context, q *sql.DB) (int, error) {
	var n int
	err := q.QueryRowContext(ctx, "SELECT COUNT(*) FROM schema_meta WHERE key LIKE 'probe_%'").Scan(&n)
	return n, err
}

// Readers on the read pool keep answering, with committed data only, while writers hold the
// single writer connection; under -race this also covers the pool handoff itself.
func TestReadPoolReadersRunAlongsideWriters(t *testing.T) {
	m := openReadPoolTestManager(t)
	ctx := context.Background()

	const writers, readers, writesEach = 3, 4, 40
	var committed atomic.Int64
	var wg sync.WaitGroup
	errs := make(chan error, writers+readers)
	stop := make(chan struct{})

	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < writesEach; i++ {
				err := m.WriteMain(ctx, func(tx *sql.Tx) error {
					_, err := tx.ExecContext(ctx, "INSERT INTO schema_meta (key, value) VALUES (?, 'x')", fmt.Sprintf("probe_%d_%d", w, i))
					time.Sleep(time.Millisecond)
					return err
				})
				if err != nil {
					errs <- fmt.Errorf("writer %d: %w", w, err)
					return
				}
				committed.Add(1)
			}
		}(w)
	}

	var reads atomic.Int64
	var rg sync.WaitGroup
	for r := 0; r < readers; r++ {
		rg.Add(1)
		go func(r int) {
			defer rg.Done()
			last := 0
			for {
				select {
				case <-stop:
					return
				default:
				}
				floor := int(committed.Load())
				n, err := countProbeRows(ctx, m.ReadMain())
				if err != nil {
					errs <- fmt.Errorf("reader %d: %w", r, err)
					return
				}
				if n < last || n < floor {
					errs <- fmt.Errorf("reader %d saw %d rows after %d (committed floor %d)", r, n, last, floor)
					return
				}
				last = n
				reads.Add(1)
			}
		}(r)
	}

	wg.Wait()
	close(stop)
	rg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if reads.Load() == 0 {
		t.Fatal("no reads completed")
	}
	if n, err := countProbeRows(ctx, m.ReadMain()); err != nil || n != writers*writesEach {
		t.Fatalf("final count = %d (err %v), want %d", n, err, writers*writesEach)
	}
}

// A long write transaction must not hold up the read pool, and its rows stay invisible until commit.
func TestReadPoolDoesNotWaitForLongWriteTransaction(t *testing.T) {
	m := openReadPoolTestManager(t)
	ctx := context.Background()

	if err := m.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO schema_meta (key, value) VALUES ('probe_seed', 'x')")
		return err
	}); err != nil {
		t.Fatal(err)
	}

	type result struct {
		n       int
		err     error
		elapsed time.Duration
	}
	got := make(chan result, 1)
	release := make(chan struct{})
	writeDone := make(chan error, 1)
	go func() {
		writeDone <- m.WriteMain(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, "INSERT INTO schema_meta (key, value) VALUES ('probe_pending', 'x')"); err != nil {
				return err
			}
			go func() {
				readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
				defer cancel()
				start := time.Now()
				n, err := countProbeRows(readCtx, m.ReadMain())
				got <- result{n, err, time.Since(start)}
				close(release)
			}()
			select {
			case <-release:
			case <-time.After(5 * time.Second):
			}
			return nil
		})
	}()

	res := <-got
	if err := <-writeDone; err != nil {
		t.Fatalf("WriteMain: %v", err)
	}
	if res.err != nil {
		t.Fatalf("read during open write transaction: %v (after %v)", res.err, res.elapsed)
	}
	if res.n != 1 {
		t.Fatalf("read during open write transaction saw %d rows, want only the committed 1", res.n)
	}
	if n, err := countProbeRows(ctx, m.ReadMain()); err != nil || n != 2 {
		t.Fatalf("after commit count = %d (err %v), want 2", n, err)
	}
}

// Readers that keep going through a restore never hit a closed pool or a data race, and see the
// restored content once it is done.
func TestReadPoolSurvivesConcurrentRestore(t *testing.T) {
	m := openReadPoolTestManager(t)
	ctx := context.Background()

	if err := m.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO schema_meta (key, value) VALUES ('probe_before', 'x')")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	backups := t.TempDir()
	name, _, err := m.CreateVerifiedBackup(ctx, backups, "pool")
	if err != nil {
		t.Fatalf("CreateVerifiedBackup: %v", err)
	}
	for i := 0; i < 5; i++ {
		if err := m.WriteMain(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, "INSERT INTO schema_meta (key, value) VALUES (?, 'x')", fmt.Sprintf("probe_after_%d", i))
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	stop := make(chan struct{})
	errs := make(chan error, 8)
	var rg sync.WaitGroup
	for r := 0; r < 4; r++ {
		rg.Add(1)
		go func(r int) {
			defer rg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				if _, err := countProbeRows(ctx, m.ReadMain()); err != nil {
					errs <- fmt.Errorf("reader %d: %w", r, err)
					return
				}
			}
		}(r)
	}

	time.Sleep(20 * time.Millisecond)
	restoreErr := m.RestoreMain(ctx, filepath.Join(backups, name))
	time.Sleep(20 * time.Millisecond)
	close(stop)
	rg.Wait()
	close(errs)
	if restoreErr != nil {
		t.Fatalf("RestoreMain: %v", restoreErr)
	}
	for err := range errs {
		t.Fatal(err)
	}

	if m.ReadMain() == m.Main {
		t.Fatal("read pool was not reopened after restore")
	}
	if n, err := countProbeRows(ctx, m.ReadMain()); err != nil || n != 1 {
		t.Fatalf("after restore count = %d (err %v), want the 1 backed-up row", n, err)
	}
}
