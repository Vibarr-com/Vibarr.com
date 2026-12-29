package downloads

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func TestNativeUsenetStaysDormantWhenUnconfiguredOrDisabled(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	svc := NewService(dbm)
	defer svc.Close()
	svc.SetNativeStagingDir(filepath.Join(dir, "staging"))
	ctx := context.Background()

	// Fresh install with zero Usenet clients: native NZB engine must stay completely dormant.
	if svc.HasEnabledNativeUsenet(ctx) {
		t.Fatalf("expected HasEnabledNativeUsenet=false on fresh install")
	}
	if svc.RestoreNativeQueueIfEnabled(ctx) {
		t.Fatalf("expected RestoreNativeQueueIfEnabled=false when no Usenet client exists")
	}
	if svc.NativeEngineRestored() || svc.NativeEngineRunning() {
		t.Fatalf("expected native Usenet engine to stay unrestored and stopped when unused")
	}

	// Add an enabled built-in Usenet client, then block NZB via torrent_only workspace mode.
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx,
			`INSERT INTO download_clients (name, kind, base_url, enabled, created_at, updated_at) VALUES ('Built-In', 'vibarr_usenet', 'nntp://news.example.com:563', 1, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`)
		if e != nil {
			return e
		}
		_, e = tx.ExecContext(ctx,
			`INSERT OR REPLACE INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'download_mode', '"torrent"', '2026-01-01T00:00:00Z')`)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	if svc.HasEnabledNativeUsenet(ctx) || svc.RestoreNativeQueueIfEnabled(ctx) {
		t.Fatalf("expected native Usenet to remain dormant in torrent_only mode")
	}
	if svc.NativeEngineRestored() {
		t.Fatalf("native Usenet must not restore when protocol is torrent_only")
	}

	// Switch to usenet_only -> now RestoreNativeQueueIfEnabled activates cleanly.
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx,
			`INSERT OR REPLACE INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'download_mode', '"usenet"', '2026-01-01T00:00:00Z')`)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	if !svc.HasEnabledNativeUsenet(ctx) {
		t.Fatalf("expected HasEnabledNativeUsenet=true once enabled client + usenet_only mode are set")
	}
	if err := os.MkdirAll(filepath.Join(dir, "staging", nativeStateDirName), 0o700); err != nil {
		t.Fatal(err)
	}
	if !svc.RestoreNativeQueueIfEnabled(ctx) || !svc.NativeEngineRestored() {
		t.Fatalf("expected RestoreNativeQueueIfEnabled=true to initialize native engine")
	}
}

func TestDrainForRestoreRefusesUntilBlockedNativeWorkerExits(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	svc := NewService(dbm)
	defer svc.Close()
	svc.SetNativeStagingDir(filepath.Join(dir, "staging"))

	// Simulate an active native worker loop that does not exit before a short deadline.
	block := make(chan struct{})
	done := make(chan struct{})
	e := svc.native
	e.mu.Lock()
	e.running = true
	e.restored = true
	e.loopDone = done
	e.mu.Unlock()
	go func() {
		defer close(done)
		<-block
	}()

	shortCtx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	if err := svc.DrainForRestore(shortCtx); err == nil {
		t.Fatal("DrainForRestore must return an error when the native worker has not exited")
	}
	// Engine must stay stopped and preserve loopDone while the old worker is still alive.
	e.mu.Lock()
	stillStopped := e.stopped
	stillTracked := e.loopDone == done
	e.mu.Unlock()
	if !stillStopped || !stillTracked {
		t.Fatalf("engine state mutated before worker exit: stopped=%v sameLoopDone=%v", stillStopped, stillTracked)
	}

	// Once the blocked worker exits, DrainForRestore completes and keeps the engine suspended
	// until ResumeAfterRestore is explicitly called so live polling cannot restart it mid-restore.
	close(block)
	if err := svc.DrainForRestore(context.Background()); err != nil {
		t.Fatalf("DrainForRestore after worker exit: %v", err)
	}
	if svc.NativeEngineRestored() || svc.NativeEngineRunning() {
		t.Fatalf("expected native engine reset after confirmed drain")
	}
	e.Restore(context.Background())
	if svc.NativeEngineRestored() || svc.NativeEngineRunning() {
		t.Fatalf("native engine must stay dormant until ResumeAfterRestore is called")
	}
	svc.ResumeAfterRestore()
	e.mu.Lock()
	resumed := !e.stopped
	e.mu.Unlock()
	if !resumed {
		t.Fatalf("expected ResumeAfterRestore to clear stopped state")
	}
}

func TestDrainForRestoreWaitsForInflightCompletionHook(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	svc := NewService(dbm)
	defer svc.Close()
	svc.SetNativeStagingDir(filepath.Join(dir, "staging"))

	hookStarted := make(chan struct{})
	hookRelease := make(chan struct{})

	// Drive the REAL finishJob completion-hook registration path instead of manual hookWG.Add.
	job := &nativeUsenetJob{
		ExternalID: "vbr_test_hook_drain",
		Title:      "Hook Drain Test",
		Category:   "movies",
		OutputDir:  filepath.Join(dir, "staging", "hook-drain"),
	}
	e := svc.native
	e.mu.Lock()
	e.onFinished = func() {
		close(hookStarted)
		<-hookRelease
	}
	e.queue = append(e.queue, job)
	e.mu.Unlock()
	go e.finishJob(job, false, "")
	<-hookStarted

	shortCtx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	if err := svc.DrainForRestore(shortCtx); err == nil {
		close(hookRelease)
		t.Fatal("DrainForRestore must not succeed while an in-flight completion hook is still running")
	}
	if svc.CloseWithTimeout(40 * time.Millisecond) {
		close(hookRelease)
		t.Fatal("CloseWithTimeout must return false while an in-flight completion hook is still running")
	}
	close(hookRelease)
	if !svc.CloseWithTimeout(2 * time.Second) {
		t.Fatal("CloseWithTimeout must return true after completion hook exits")
	}
	if err := svc.DrainForRestore(context.Background()); err != nil {
		t.Fatalf("DrainForRestore after completion hook exited: %v", err)
	}
}

func TestNativeCloseWithTimeoutBoundsStalledJobPersistence(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	svc := NewService(dbm)
	svc.SetNativeStagingDir(filepath.Join(dir, "staging"))
	e := svc.native
	persistRelease := make(chan struct{})
	e.mu.Lock()
	e.queue = append(e.queue, &nativeUsenetJob{
		ExternalID: "vbr_test_stalled_persist",
		Title:      "Stalled Persistence Probe",
		Category:   "movies",
		OutputDir:  filepath.Join(dir, "staging", "stalled"),
	})
	e.persistJobHook = func(ctx context.Context, job *nativeUsenetJob, nzbBytes []byte) error {
		select {
		case <-persistRelease:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	e.mu.Unlock()

	t0 := time.Now()
	ok := svc.CloseWithTimeout(120 * time.Millisecond)
	elapsed := time.Since(t0)
	close(persistRelease)
	if ok {
		t.Fatalf("CloseWithTimeout(120ms) returned true despite stalled job persistence (elapsed=%v)", elapsed)
	}
	if elapsed > 600*time.Millisecond {
		t.Fatalf("CloseWithTimeout(120ms) exceeded deadline on stalled job persistence: elapsed=%v", elapsed)
	}
}
