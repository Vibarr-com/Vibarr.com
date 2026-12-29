package backup

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func openTestDB(t *testing.T) (*db.Manager, string) {
	t.Helper()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	return dbm, filepath.Join(dir, "backups")
}

func seedOwnerAndTitle(t *testing.T, dbm *db.Manager, title string) {
	t.Helper()
	now := time.Now().UTC().Format(time.RFC3339)
	err := dbm.WriteMain(context.Background(), func(tx *sql.Tx) error {
		if _, err := tx.Exec("INSERT INTO users (username, password_hash, role, disabled, created_at) VALUES ('owner', 'hash', 'owner', 0, ?)", now); err != nil {
			return err
		}
		if _, err := tx.Exec("INSERT INTO sessions (token_hash, user_id, created_at, expires_at) VALUES ('tok123', 1, ?, ?)", now, now); err != nil {
			return err
		}
		if _, err := tx.Exec("INSERT INTO titles (media_type, tmdb_id, title, year, created_at, updated_at) VALUES ('movie', 101, ?, 2026, ?, ?)", title, now, now); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
}

func TestVerifyDryRunAndSafeRestoreInPlace(t *testing.T) {
	ctx := context.Background()
	dbm, backupsDir := openTestDB(t)
	seedOwnerAndTitle(t, dbm, "State A Original")

	pass := "offsite-backup-passphrase-2026"
	tmpDir := filepath.Join(backupsDir, ".tmp")
	archivePath, _, _, err := ExportToFile(ctx, dbm, tmpDir, "0.0.26", pass, testKDF)
	if err != nil {
		t.Fatalf("ExportToFile: %v", err)
	}
	archiveBytes, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(archivePath)

	// Mutate live DB to State B
	now := time.Now().UTC().Format(time.RFC3339)
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE titles SET title = 'State B Mutated', updated_at = ?", now)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Dry-run verify must NOT modify live DB
	rep, err := VerifyArchive(ctx, bytes.NewReader(archiveBytes), tmpDir, pass)
	if err != nil {
		t.Fatalf("VerifyArchive: %v", err)
	}
	if !rep.OK || rep.Counts.Owners != 1 || rep.Counts.Titles != 1 {
		t.Fatalf("unexpected verify report: %+v", rep)
	}
	var currentTitle string
	_ = dbm.Main.QueryRowContext(ctx, "SELECT title FROM titles LIMIT 1").Scan(&currentTitle)
	if currentTitle != "State B Mutated" {
		t.Fatalf("dry-run verify modified DB! got %q", currentTitle)
	}

	// 2. Concurrent readers during in-place restore (must pass under -race with zero errors!)
	mainPtrBefore := dbm.Main
	var stopReaders atomic.Bool
	var readerErrs atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !stopReaders.Load() {
				var cnt int
				if err := dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM titles").Scan(&cnt); err != nil {
					readerErrs.Add(1)
					return
				}
			}
		}()
	}

	var paused, resumed bool
	res, err := RestoreArchive(ctx, dbm, bytes.NewReader(archiveBytes), backupsDir, pass,
		func() { paused = true },
		func() { resumed = true },
	)
	stopReaders.Store(true)
	wg.Wait()

	if err != nil {
		t.Fatalf("RestoreArchive: %v", err)
	}
	if !paused || !resumed {
		t.Fatalf("expected worker pause & resume hooks to run: paused=%v resumed=%v", paused, resumed)
	}
	if readerErrs.Load() > 0 {
		t.Fatalf("concurrent readers saw %d errors during online restore", readerErrs.Load())
	}
	if dbm.Main != mainPtrBefore {
		t.Fatalf("dbm.Main pointer changed — must restore in place!")
	}
	if !res.Restored || !res.ReloginRequired || res.PreRestoreSnapshot == "" {
		t.Fatalf("unexpected restore result: %+v", res)
	}

	// Verify restored data equals State A
	_ = dbm.Main.QueryRowContext(ctx, "SELECT title FROM titles LIMIT 1").Scan(&currentTitle)
	if currentTitle != "State A Original" {
		t.Fatalf("after restore, got title %q, want 'State A Original'", currentTitle)
	}
	// Verify all sessions were revoked
	var sessCount int
	_ = dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM sessions").Scan(&sessCount)
	if sessCount != 0 {
		t.Fatalf("expected 0 sessions after restore, got %d", sessCount)
	}
	// Verify pre_restore snapshot exists and holds State B
	prePath := filepath.Join(backupsDir, res.PreRestoreSnapshot)
	preDB, err := sql.Open("sqlite", db.SQLiteFileURI(prePath, true))
	if err != nil {
		t.Fatalf("open pre_restore snapshot: %v", err)
	}
	var preTitle string
	_ = preDB.QueryRow("SELECT title FROM titles LIMIT 1").Scan(&preTitle)
	_ = preDB.Close()
	if preTitle != "State B Mutated" {
		t.Fatalf("pre_restore snapshot holds %q, want 'State B Mutated'", preTitle)
	}
}

func TestRestoreRejectsTriggerMissingTableAndNoOwner(t *testing.T) {
	ctx := context.Background()

	// 1. Trigger in schema -> ErrUntrustedSchema
	t.Run("reject_trigger", func(t *testing.T) {
		dbm, _ := openTestDB(t)
		seedOwnerAndTitle(t, dbm, "Triggered")
		_, err := dbm.Main.Exec(`CREATE TRIGGER evil AFTER INSERT ON users BEGIN UPDATE users SET role='owner'; END`)
		if err != nil {
			t.Fatal(err)
		}
		tmp := t.TempDir()
		snap, _, err := dbm.CreateVerifiedBackup(ctx, tmp, "trig")
		if err != nil {
			t.Fatal(err)
		}
		_, err = InspectSQLiteSnapshot(ctx, filepath.Join(tmp, snap))
		if !errors.Is(err, ErrUntrustedSchema) {
			t.Fatalf("got %v, want ErrUntrustedSchema", err)
		}
	})

	// 2. No active owner -> ErrNoActiveOwner
	t.Run("reject_no_owner", func(t *testing.T) {
		dbm, _ := openTestDB(t)
		seedOwnerAndTitle(t, dbm, "NoOwner")
		_, _ = dbm.Main.Exec("UPDATE users SET disabled = 1 WHERE role = 'owner'")
		tmp := t.TempDir()
		snap, _, err := dbm.CreateVerifiedBackup(ctx, tmp, "noowner")
		if err != nil {
			t.Fatal(err)
		}
		_, err = InspectSQLiteSnapshot(ctx, filepath.Join(tmp, snap))
		if !errors.Is(err, ErrNoActiveOwner) {
			t.Fatalf("got %v, want ErrNoActiveOwner", err)
		}
	})

	// 3. Missing core table -> ErrCorrupt
	t.Run("reject_missing_core_table", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "bare.db")
		conn, err := sql.Open("sqlite", p)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = conn.Exec("CREATE TABLE users (id INTEGER PRIMARY KEY, role TEXT, disabled INTEGER); INSERT INTO users VALUES (1,'owner',0);")
		_ = conn.Close()
		_, err = InspectSQLiteSnapshot(ctx, p)
		if !errors.Is(err, ErrCorrupt) {
			t.Fatalf("got %v, want ErrCorrupt", err)
		}
	})
}

func TestRestorePageSizeMismatch(t *testing.T) {
	ctx := context.Background()
	dbm, backupsDir := openTestDB(t)
	seedOwnerAndTitle(t, dbm, "Live 4K")

	// Build a valid backup with page_size=8192
	srcDir := t.TempDir()
	srcDBPath := filepath.Join(srcDir, "src8k.db")
	srcConn, err := sql.Open("sqlite", srcDBPath)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = srcConn.Exec("PRAGMA page_size = 8192; VACUUM;")
	_ = srcConn.Close()

	srcMgr, err := db.Open(srcDBPath, filepath.Join(srcDir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	seedOwnerAndTitle(t, srcMgr, "From 8K Page DB")
	pass := "page-size-mismatch-passphrase"
	archivePath, _, _, err := ExportToFile(ctx, srcMgr, filepath.Join(srcDir, "tmp"), "0.0.26", pass, testKDF)
	_ = srcMgr.Close()
	if err != nil {
		t.Fatalf("ExportToFile 8k: %v", err)
	}
	raw, _ := os.ReadFile(archivePath)

	res, err := RestoreArchive(ctx, dbm, bytes.NewReader(raw), backupsDir, pass, nil, nil)
	if err != nil {
		t.Fatalf("RestoreArchive with page_size mismatch: %v", err)
	}
	var got string
	_ = dbm.Main.QueryRowContext(ctx, "SELECT title FROM titles LIMIT 1").Scan(&got)
	if got != "From 8K Page DB" {
		t.Fatalf("got %q, want 'From 8K Page DB'", got)
	}
	if len(res.Report.Warnings) == 0 {
		t.Fatalf("expected page_size normalization warning")
	}
}
