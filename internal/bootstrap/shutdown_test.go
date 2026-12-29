package bootstrap

import (
	"bytes"
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
)

func TestAppShutdownClosesAdmissionAndEnforcesSingleDeadline(t *testing.T) {
	dir := t.TempDir()
	cfg, err := config.Load("127.0.0.1", 0, filepath.Join(dir, "config"))
	if err != nil {
		t.Fatal(err)
	}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	app := NewApp(cfg, dbm, auth.NewService(dbm, 168), events.NewBus(dbm), jobs.NewQueue(dbm))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app.Start(ctx)

	start := time.Now()
	ok := app.Shutdown(2 * time.Second)
	elapsed := time.Since(start)
	if !ok {
		t.Fatalf("expected clean App.Shutdown to return true, elapsed=%v", elapsed)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("App.Shutdown exceeded declared budget: %v", elapsed)
	}

	// Verify async admission stays permanently closed after Shutdown (cannot admit new work)
	// and zero-budget CloseWithTimeout(0) returns immediately instead of waiting 20 seconds.
	zeroStart := time.Now()
	if !app.Server.Downloads().CloseWithTimeout(0) {
		t.Fatal("CloseWithTimeout(0) on already-closed downloader should return true immediately")
	}
	if time.Since(zeroStart) > 500*time.Millisecond {
		t.Fatalf("CloseWithTimeout(0) took too long: %v", time.Since(zeroStart))
	}
	if !app.Server.DrainAsyncWorkWithTimeout(50 * time.Millisecond) {
		t.Fatal("DrainAsyncWorkWithTimeout failed after Shutdown")
	}
	if !app.Server.Connect().DrainAsyncWithTimeout(50 * time.Millisecond) {
		t.Fatal("Connect().DrainAsyncWithTimeout failed after Shutdown")
	}
}

func TestAppShutdownZeroBudgetDoesNotOverrunOnSlowBackgroundTask(t *testing.T) {
	dir := t.TempDir()
	cfg, err := config.Load("127.0.0.1", 0, filepath.Join(dir, "config"))
	if err != nil {
		t.Fatal(err)
	}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	app := NewApp(cfg, dbm, auth.NewService(dbm, 168), events.NewBus(dbm), jobs.NewQueue(dbm))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app.Start(ctx)

	// Block one tracked background goroutine so waitTimeout(&a.bg, remaining()) exhausts the
	// entire 150ms shutdown budget, forcing every subsequent drain stage to receive remaining()==0.
	release := make(chan struct{})
	app.bg.Add(1)
	go func() {
		defer app.bg.Done()
		<-release
	}()

	t0 := time.Now()
	stopped := app.Shutdown(150 * time.Millisecond)
	elapsed := time.Since(t0)
	close(release)
	if stopped {
		t.Fatalf("expected Shutdown(150ms) to return false while background goroutine is blocked (elapsed=%v)", elapsed)
	}
	if elapsed > 1*time.Second {
		t.Fatalf("Shutdown(150ms) overran its declared budget (possible zero-timeout escalation): elapsed=%v", elapsed)
	}
	// Ensure maintenance restart cannot reopen admission after Shutdown has already run.
	app.restartAfterMaintenance(context.Background())
	if app.isStarted() {
		t.Fatal("restartAfterMaintenance unexpectedly restarted app after Shutdown")
	}
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestAppShutdownNamesTheStageThatDidNotStop(t *testing.T) {
	dir := t.TempDir()
	cfg, err := config.Load("127.0.0.1", 0, filepath.Join(dir, "config"))
	if err != nil {
		t.Fatal(err)
	}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	app := NewApp(cfg, dbm, auth.NewService(dbm, 168), events.NewBus(dbm), jobs.NewQueue(dbm))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app.Start(ctx)

	release := make(chan struct{})
	defer close(release)
	app.bg.Add(1)
	go func() {
		defer app.bg.Done()
		<-release
	}()

	logs := &lockedBuffer{}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, nil)))
	defer slog.SetDefault(previous)

	if app.Shutdown(300 * time.Millisecond) {
		t.Fatal("Shutdown reported a clean stop while a background loop was still running")
	}
	if got := logs.String(); !strings.Contains(got, `stuck_at="background loops"`) {
		t.Fatalf("the shutdown warning should name the stage that did not stop, got:\n%s", got)
	}
}

func TestAppShutdownEndsOpenEventStreamsAtOnce(t *testing.T) {
	dir := t.TempDir()
	cfg, err := config.Load("127.0.0.1", 0, filepath.Join(dir, "config"))
	if err != nil {
		t.Fatal(err)
	}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	app := NewApp(cfg, dbm, auth.NewService(dbm, 168), events.NewBus(dbm), jobs.NewQueue(dbm))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app.Start(ctx)

	openStream := app.Server.Maintenance().StreamStopCh()
	select {
	case <-openStream:
		t.Fatal("streams were told to stop while the app was running")
	default:
	}

	// The slow background loop stands in for anything that keeps Shutdown busy: streams must be
	// told to stop before that wait, not after it.
	release := make(chan struct{})
	app.bg.Add(1)
	go func() {
		defer app.bg.Done()
		<-release
	}()
	done := make(chan struct{})
	go func() {
		app.Shutdown(5 * time.Second)
		close(done)
	}()
	select {
	case <-openStream:
	case <-time.After(2 * time.Second):
		t.Fatal("an open event stream was not told to stop when shutdown began")
	}
	close(release)
	<-done

	select {
	case <-app.Server.Maintenance().StreamStopCh():
	default:
		t.Fatal("a stream opened after shutdown began would stay open")
	}
}
