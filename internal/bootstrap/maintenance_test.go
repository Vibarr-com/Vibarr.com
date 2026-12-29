package bootstrap

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/backup"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
)

func newTestApp(t *testing.T) *App {
	t.Helper()
	cfg, err := config.Load("127.0.0.1", 9705, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatal(err)
	}
	app := NewApp(cfg, dbm, auth.NewService(dbm, 168), events.NewBus(dbm), jobs.NewQueue(dbm))
	t.Cleanup(func() {
		app.Shutdown(5 * time.Second)
		_ = dbm.Close()
	})
	return app
}

func (a *App) isStarted() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.started
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestMaintenanceStopsAndRestartsBackgroundWork(t *testing.T) {
	app := newTestApp(t)
	app.Start(context.Background())
	waitFor(t, "worker running", func() bool { return app.Server.Worker().Snapshot().Running })

	release, err := app.Server.Maintenance().Begin(context.Background())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if app.isStarted() || app.Server.Worker().Snapshot().Running {
		t.Fatal("background work must be stopped during exclusive maintenance")
	}
	if !app.Server.Worker().IsPaused() {
		t.Fatal("worker must be paused during exclusive maintenance")
	}
	release()
	if !app.isStarted() || app.Server.Worker().IsPaused() {
		t.Fatal("background work must start again after maintenance")
	}
	waitFor(t, "worker running again", func() bool { return app.Server.Worker().Snapshot().Running })
}

func TestMaintenanceRefusedWhenBackgroundWorkDoesNotStop(t *testing.T) {
	app := newTestApp(t)
	app.DrainTimeout = 100 * time.Millisecond
	app.Start(context.Background())

	block := make(chan struct{})
	app.track(context.Background(), func(context.Context) { <-block })

	_, err := app.Server.Maintenance().Begin(context.Background())
	if !errors.Is(err, backup.ErrMaintenanceBusy) {
		t.Fatalf("stuck background task: %v", err)
	}
	if app.Server.Maintenance().Active() {
		t.Fatal("requests must be accepted again after a refused maintenance")
	}
	if app.isStarted() {
		t.Fatal("background work must not restart while the old work is still running")
	}
	// A second maintenance attempt while the previous drain is still running must also be refused.
	if _, err2 := app.Server.Maintenance().Begin(context.Background()); !errors.Is(err2, backup.ErrMaintenanceBusy) {
		t.Fatalf("second restore during active drain = %v, want ErrMaintenanceBusy", err2)
	}
	close(block)
	waitFor(t, "background restart after the stuck task exits", app.isStarted)
}

func TestMaintenanceDoesNotRestartAfterShutdown(t *testing.T) {
	app := newTestApp(t)
	app.Start(context.Background())
	release, err := app.Server.Maintenance().Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	app.Shutdown(5 * time.Second)
	release()
	if app.isStarted() {
		t.Fatal("maintenance must not restart background work during shutdown")
	}
}

func TestPostSwapFailureLocksMaintenanceUntilRestart(t *testing.T) {
	ctx := context.Background()
	app := newTestApp(t)
	if _, err := app.Auth.CreateOwner(ctx, "owner", "StrongOwnerPass123!"); err != nil {
		t.Fatal(err)
	}
	app.Start(ctx)
	waitFor(t, "worker running", func() bool { return app.Server.Worker().Snapshot().Running })

	ts := httptest.NewServer(app.Server.Handler())
	defer ts.Close()

	// Sign in as owner through the real production HTTP handler so authenticated routes and SSE are exercised.
	loginResp, err := http.Post(ts.URL+"/api/v1/auth/login", "application/json", strings.NewReader(`{"username":"owner","password":"StrongOwnerPass123!"}`))
	if err != nil || loginResp.StatusCode != http.StatusOK {
		t.Fatalf("owner login failed: %v %v", err, loginResp)
	}
	var ownerCookie *http.Cookie
	for _, c := range loginResp.Cookies() {
		if c.Name == "vibarr_session" {
			ownerCookie = c
		}
	}
	loginResp.Body.Close()
	if ownerCookie == nil {
		t.Fatal("missing vibarr_session cookie")
	}

	// Open a live SSE connection BEFORE maintenance begins and confirm Begin() disconnects it cleanly.
	sseReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/events", nil)
	sseReq.AddCookie(ownerCookie)
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil || sseResp.StatusCode != http.StatusOK {
		t.Fatalf("open SSE stream failed: %v %v", err, sseResp)
	}
	sseClosed := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, sseResp.Body)
		_ = sseResp.Body.Close()
		close(sseClosed)
	}()

	release, err := app.Server.Maintenance().Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	select {
	case <-sseClosed:
	case <-time.After(3 * time.Second):
		t.Fatal("existing SSE connection did not close promptly when exclusive maintenance began")
	}
	// Simulate a failure after the live database swap occurred.
	app.Server.Maintenance().LockForRecovery("simulated post-swap placement failure")
	release()

	if !app.Server.Maintenance().RecoveryLocked() {
		t.Fatal("expected maintenance gate to stay locked for recovery")
	}
	if app.isStarted() || app.Server.Worker().Snapshot().Running {
		t.Fatal("background workers must NOT resume after a post-swap failure")
	}
	// Exercise the REAL app.Server.Handler() across GET, HEAD, PATCH, POST restore, and SSE; health stays 200.
	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/v1/downloads/live", ""},
		{http.MethodHead, "/api/v1/downloads/live", ""},
		{http.MethodGet, "/api/v1/connect/v1/discover", ""},
		{http.MethodGet, "/api/v1/library/roots", ""},
		{http.MethodPatch, "/api/v1/settings", `{"instance_name":"Blocked"}`},
		{http.MethodPost, "/api/v1/system/backups/restore", ""},
		{http.MethodGet, "/api/v1/events", ""},
	} {
		req, _ := http.NewRequest(tc.method, ts.URL+tc.path, strings.NewReader(tc.body))
		req.AddCookie(ownerCookie)
		if tc.body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, derr := http.DefaultClient.Do(req)
		if derr != nil {
			t.Fatalf("%s %s: %v", tc.method, tc.path, derr)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("%s %s during recovery lock = %d (%s), want 503", tc.method, tc.path, resp.StatusCode, string(raw))
		}
		if tc.method != http.MethodHead {
			var body map[string]string
			if err := json.Unmarshal(raw, &body); err != nil || body["code"] != "recovery_required" {
				t.Fatalf("%s %s recovery body = %s, want code=recovery_required", tc.method, tc.path, string(raw))
			}
		}
	}
	healthResp, err := http.Get(ts.URL + "/api/v1/health")
	if err != nil {
		t.Fatal(err)
	}
	healthResp.Body.Close()
	if healthResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/health during recovery lock = %d, want 200", healthResp.StatusCode)
	}
	if _, err := app.Server.Maintenance().Begin(ctx); !errors.Is(err, backup.ErrMaintenanceBusy) {
		t.Fatalf("Begin during recovery lock = %v, want ErrMaintenanceBusy", err)
	}
}

func TestConcurrentRestoreWithActiveBackgroundWriters(t *testing.T) {
	ctx := context.Background()
	app := newTestApp(t)
	if _, err := app.Auth.CreateOwner(ctx, "owner", "StrongOwnerPass123!"); err != nil {
		t.Fatal(err)
	}
	if err := app.DB.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx,
			`INSERT INTO titles (tmdb_id, media_type, title, year, monitored, created_at, updated_at) VALUES (555, 'movie', 'Snapshot Alpha', 2024, 1, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`)
		return e
	}); err != nil {
		t.Fatal(err)
	}

	// Export an encrypted archive of Snapshot Alpha.
	tmpDir := filepath.Join(app.Config.BackupsDir(), ".tmp")
	outPath, _, _, err := backup.ExportArchive(ctx, app.DB, app.Config.ConfigDir, tmpDir, "test", "ConcurrentPass123!", backup.KDFParams{Time: 1, MemoryKiB: 8 * 1024, Threads: 1})
	if err != nil {
		t.Fatal(err)
	}
	archiveBytes, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(outPath)

	// Mutate live DB to State Beta before starting background subsystems.
	if err := app.DB.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, `UPDATE titles SET title = 'Live Beta' WHERE tmdb_id = 555`)
		return e
	}); err != nil {
		t.Fatal(err)
	}

	app.Start(ctx)
	waitFor(t, "worker running", func() bool { return app.Server.Worker().Snapshot().Running })

	// Hammer the server with concurrent read/write HTTP requests while performing 3 real SQLite restores.
	var stopWriters atomic.Bool
	var okWrites, okReads, rejectedWrites503, rejectedReads503, unexpected atomic.Int64
	var wg sync.WaitGroup
	handler := app.Server.Maintenance().Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			if err := app.DB.WriteMain(r.Context(), func(tx *sql.Tx) error {
				_, e := tx.ExecContext(r.Context(), `UPDATE titles SET year = 2025 WHERE tmdb_id = 555`)
				return e
			}); err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
		} else {
			var n int
			if err := app.DB.ReadMain().QueryRowContext(r.Context(), `SELECT COUNT(*) FROM titles`).Scan(&n); err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
		}
		w.WriteHeader(http.StatusOK)
	}))

	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for !stopWriters.Load() {
				method := http.MethodGet
				if id%2 == 0 {
					method = http.MethodPost
				}
				rec := httptest.NewRecorder()
				req := httptest.NewRequest(method, "/api/v1/settings", nil)
				handler.ServeHTTP(rec, req)
				switch rec.Code {
				case http.StatusOK:
					if method == http.MethodPost {
						okWrites.Add(1)
					} else {
						okReads.Add(1)
					}
				case http.StatusServiceUnavailable:
					if method == http.MethodPost {
						rejectedWrites503.Add(1)
					} else {
						rejectedReads503.Add(1)
					}
				default:
					unexpected.Add(1)
				}
				time.Sleep(2 * time.Millisecond)
			}
		}(i)
	}

	for round := 0; round < 3; round++ {
		res, rerr := backup.Restore(ctx, app.DB, bytes.NewReader(archiveBytes), backup.RestoreOptions{
			BackupsDir: app.Config.BackupsDir(),
			ConfigDir:  app.Config.ConfigDir,
			MainDBPath: app.Config.MainDBPath(),
			Passphrase: "ConcurrentPass123!",
			Exclusive:  app.Server.Maintenance().Begin,
		})
		if rerr != nil {
			stopWriters.Store(true)
			wg.Wait()
			t.Fatalf("restore round %d failed: %v", round, rerr)
		}
		if !res.Restored {
			t.Fatalf("restore round %d reported Restored=false", round)
		}
		time.Sleep(15 * time.Millisecond)
	}

	stopWriters.Store(true)
	wg.Wait()
	if unexpected.Load() != 0 {
		t.Fatalf("observed %d unexpected HTTP/SQLite errors during concurrent restores", unexpected.Load())
	}
	if okWrites.Load() == 0 || okReads.Load() == 0 || rejectedWrites503.Load() == 0 || rejectedReads503.Load() == 0 {
		t.Fatalf("expected accepted and 503-rejected reads and writes during restore: okWrites=%d okReads=%d rejectedWrites503=%d rejectedReads503=%d",
			okWrites.Load(), okReads.Load(), rejectedWrites503.Load(), rejectedReads503.Load())
	}
	waitFor(t, "worker running after restores", func() bool { return app.Server.Worker().Snapshot().Running })

	var gotTitle string
	if err := app.DB.ReadMain().QueryRowContext(ctx, `SELECT title FROM titles WHERE tmdb_id = 555`).Scan(&gotTitle); err != nil {
		t.Fatal(err)
	}
	if gotTitle != "Snapshot Alpha" {
		t.Fatalf("title after concurrent restores = %q, want Snapshot Alpha", gotTitle)
	}
}
