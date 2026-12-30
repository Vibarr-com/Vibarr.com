package db

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func isBusyErr(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "sqlite_busy") || strings.Contains(s, "database is locked") || strings.Contains(s, "database table is locked")
}

// Background jobs write in batches while requests read and playback saves progress; maintenance,
// a manual checkpoint, statistics and a backup run in between. Nothing may report a busy database
// and a progress save must never wait long.
func TestBackgroundWritersNeverBusyAndProgressSavesStayFast(t *testing.T) {
	if testing.Short() {
		t.Skip("stress test")
	}
	m := openReadPoolTestManager(t)
	ctx := context.Background()
	backups := filepath.Join(t.TempDir(), "backups")

	var failures sync.Map
	fail := func(who string, err error) {
		if err != nil {
			failures.LoadOrStore(who, err)
		}
	}
	const upsertProbe = "INSERT INTO stress_probe (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value"
	for _, w := range []func(context.Context, func(*sql.Tx) error) error{m.WriteMain, m.WriteActivity, m.WriteCache} {
		if err := w(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, "CREATE TABLE stress_probe (key TEXT PRIMARY KEY, value TEXT NOT NULL)")
			return err
		}); err != nil {
			t.Fatalf("create probe table: %v", err)
		}
	}
	batch := func(db func(context.Context, func(*sql.Tx) error) error, prefix string, rows int) error {
		return db(ctx, func(tx *sql.Tx) error {
			for i := 0; i < rows; i++ {
				if _, err := tx.ExecContext(ctx, upsertProbe, fmt.Sprintf("probe_%s_%d", prefix, i), strings.Repeat("v", 256)); err != nil {
					return err
				}
			}
			return nil
		})
	}

	stop := make(chan struct{})
	var wg sync.WaitGroup
	loop := func(name string, pause time.Duration, fn func(n int) error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for n := 0; ; n++ {
				select {
				case <-stop:
					return
				default:
				}
				fail(name, fn(n))
				time.Sleep(pause)
			}
		}()
	}

	loop("import lists", 2*time.Millisecond, func(r int) error { return batch(m.WriteMain, fmt.Sprintf("lists_%d", r%8), 50) })
	loop("hunt", time.Millisecond, func(r int) error { return batch(m.WriteMain, fmt.Sprintf("hunt_%d", r%8), 20) })
	loop("library scan", 2*time.Millisecond, func(r int) error { return batch(m.WriteMain, fmt.Sprintf("scan_%d", r%8), 100) })
	loop("recordings", time.Millisecond, func(r int) error { return batch(m.WriteMain, "rec", 5) })
	loop("statistics", 3*time.Millisecond, func(r int) error { return batch(m.WriteMain, fmt.Sprintf("stats_%d", r%4), 60) })
	loop("events", time.Millisecond, func(r int) error { return batch(m.WriteActivity, "ev", 50) })
	loop("cache", time.Millisecond, func(r int) error { return batch(m.WriteCache, "cache", 50) })

	var saves, reads atomic.Int64
	var slowest atomic.Int64
	for p := 0; p < 3; p++ {
		p := p
		loop("progress save", time.Millisecond, func(r int) error {
			start := time.Now()
			err := batch(m.WriteMain, fmt.Sprintf("progress_%d", p), 1)
			if d := int64(time.Since(start)); d > slowest.Load() {
				slowest.Store(d)
			}
			saves.Add(1)
			return err
		})
	}
	for r := 0; r < 4; r++ {
		loop("request read", 0, func(int) error {
			rows, err := m.ReadMain().QueryContext(ctx, "SELECT key, value FROM stress_probe LIMIT 500")
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var k, v string
				if err := rows.Scan(&k, &v); err != nil {
					return err
				}
			}
			reads.Add(1)
			return rows.Err()
		})
	}
	loop("slow reader", 5*time.Millisecond, func(int) error {
		tx, err := m.ReadMain().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		var n int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM stress_probe").Scan(&n); err != nil {
			return err
		}
		time.Sleep(150 * time.Millisecond)
		return tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM stress_probe").Scan(&n)
	})
	loop("maintenance", 400*time.Millisecond, func(int) error {
		m.Maintain(ctx, time.Now())
		return nil
	})
	loop("checkpoint", 700*time.Millisecond, func(int) error {
		rep := m.CheckpointAndOptimize(ctx)
		for _, d := range []*WALCheckpointDetail{rep.Main, rep.Activity, rep.Cache} {
			if d != nil && d.Error != "" {
				return fmt.Errorf("checkpoint: %s", d.Error)
			}
		}
		return nil
	})
	loop("statistics page", 100*time.Millisecond, func(int) error {
		m.DBStats(ctx)
		return nil
	})
	loop("backup", 500*time.Millisecond, func(r int) error {
		_, _, err := m.CreateVerifiedBackup(ctx, backups, fmt.Sprintf("stress%d", r))
		return err
	})

	time.Sleep(3 * time.Second)
	close(stop)
	wg.Wait()

	failures.Range(func(who, err any) bool {
		if isBusyErr(err.(error)) {
			t.Errorf("%s hit a busy database: %v", who, err)
		} else {
			t.Errorf("%s: %v", who, err)
		}
		return true
	})
	if saves.Load() == 0 || reads.Load() == 0 {
		t.Fatalf("no work done: %d progress saves, %d reads", saves.Load(), reads.Load())
	}
	if worst := time.Duration(slowest.Load()); worst > 4*time.Second {
		t.Errorf("slowest progress save took %s", worst)
	}
	t.Logf("%d progress saves (slowest %s), %d reads", saves.Load(), time.Duration(slowest.Load()), reads.Load())
}
