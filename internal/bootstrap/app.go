package bootstrap

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/vibarr/vibarr/internal/api"
	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/backup"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/diagnostics"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
)

// App owns application service wiring, background worker startup, maintenance quiescing,
// and graceful shutdown outside the HTTP transport package.
type App struct {
	Config *config.Config
	DB     *db.Manager
	Auth   *auth.Service
	Events *events.Bus
	Jobs   *jobs.Queue
	Server *api.Server

	// DrainTimeout bounds how long exclusive maintenance waits for background work to stop.
	DrainTimeout time.Duration

	mu          sync.Mutex
	lifecycleMu sync.Mutex
	started     bool
	starting    bool
	draining    bool
	stopped     bool
	parent      context.Context
	cancel      context.CancelFunc
	bg          sync.WaitGroup
}

func NewApp(cfg *config.Config, dbm *db.Manager, authSvc *auth.Service, bus *events.Bus, queue *jobs.Queue) *App {
	srv := api.NewServer(cfg, dbm, authSvc, bus, queue)
	app := &App{
		Config: cfg,
		DB:     dbm,
		Auth:   authSvc,
		Events: bus,
		Jobs:   queue,
		Server: srv,
	}
	srv.Maintenance().SetQuiesce(app.quiesceForMaintenance)
	return app
}

// Start launches all background subsystems under a cancellable lifecycle context.
func (a *App) Start(parent context.Context) {
	a.mu.Lock()
	if a.started || a.starting {
		a.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(parent)
	a.parent = parent
	a.cancel = cancel
	a.started = true
	a.starting = true
	a.stopped = false
	a.mu.Unlock()

	defer func() {
		a.mu.Lock()
		a.starting = false
		a.mu.Unlock()
	}()

	if _, err := backup.EnsureInstallationID(ctx, a.DB); err != nil {
		slog.Warn("could not record the installation identity", "err", err)
	}
	a.startBackground(ctx)
}

func (a *App) startBackground(ctx context.Context) {
	a.Server.Worker().Start(ctx)
	a.track(ctx, a.runIPTVAutoRefresh)
	if g := a.Server.VPNGuard(); g != nil {
		a.track(ctx, func(ctx context.Context) { g.Watch(ctx, time.Minute) })
	}
	a.track(ctx, func(ctx context.Context) { a.Server.Downloads().RestoreNativeQueueIfEnabled(ctx) })
	a.track(ctx, func(ctx context.Context) { a.Server.Downloads().RestoreBuiltInTorrents(ctx) })
	a.track(ctx, func(ctx context.Context) {
		if n, err := a.Server.Downloads().ReleaseEpisodesOfImportedPacks(ctx); err != nil {
			slog.Warn("could not check for episodes left behind by imported season packs", "err", err)
		} else if n > 0 {
			slog.Info("episodes missing from imported season packs are searched for again", "episodes", n)
		}
	})
	a.track(ctx, a.Server.Recovery().Run)
	a.track(ctx, a.Server.RunPeriodicLibraryRefresh)
	a.track(ctx, a.Server.RunPeriodicTVRefresh)
	a.track(ctx, a.Server.RunUpdateChecker)
	a.track(ctx, a.Server.RunImportListsSync)
	a.track(ctx, func(ctx context.Context) { a.DB.ScrubFreedSpace(ctx, diagnostics.FreeBytes) })
}

// track runs fn in a goroutine that exclusive maintenance and shutdown wait for.
func (a *App) track(ctx context.Context, fn func(context.Context)) {
	a.bg.Add(1)
	go func() {
		defer a.bg.Done()
		fn(ctx)
	}()
}

// runIPTVAutoRefresh refreshes due IPTV sources one minute after start, then every 10 minutes.
func (a *App) runIPTVAutoRefresh(ctx context.Context) {
	t := time.NewTimer(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			a.Server.IPTV().SyncDue(ctx)
			t.Reset(10 * time.Minute)
		}
	}
}

// Shutdown closes asynchronous work admission, cancels background subsystems, waits for active
// workers/child processes/callbacks to exit, and closes download engines cleanly — all bounded
// by one shared absolute deadline of workerTimeout.
func (a *App) Shutdown(workerTimeout time.Duration) bool {
	deadline := time.Now().Add(workerTimeout)
	remaining := func() time.Duration {
		d := time.Until(deadline)
		if d < 0 {
			return 0
		}
		return d
	}

	a.Server.Maintenance().StopStreams()

	// Serialize against maintenance restart so ResumeAsync* / startBackground can never reopen
	// admission or call a.bg.Add concurrently with a.bg.Wait.
	a.lifecycleMu.Lock()
	a.mu.Lock()
	cancel := a.cancel
	a.cancel = nil
	a.started = false
	a.stopped = true
	a.mu.Unlock()

	// Permanently close async admission before draining so finishing HTTP handlers cannot spawn
	// new background goroutines during shutdown.
	a.Server.CloseAsyncWork()
	a.Server.Importer().CloseAsync()
	a.Server.Connect().CloseAsync()
	if cancel != nil {
		cancel()
	}
	a.lifecycleMu.Unlock()

	var late []string
	stage := func(name string, ok bool) {
		if !ok {
			late = append(late, name)
		}
	}
	stage("live transcodes", runWithTimeout(a.Server.ShutdownLiveTranscodes, remaining()))
	stage("desktop browser", runWithTimeout(a.Server.ShutdownDesktopBrowser, remaining()))
	stage("job worker", a.Server.Worker().Shutdown(remaining()))
	stage("background loops", waitTimeout(&a.bg, remaining()))
	if g := a.Server.VPNGuard(); g != nil {
		stage("vpn guard", runWithTimeout(g.DrainCallbacks, remaining()))
	}
	stage("api tasks", a.Server.DrainAsyncWorkWithTimeout(remaining()))
	stage("imports", runWithTimeout(a.Server.Importer().DrainAsync, remaining()))
	stage("connections", a.Server.Connect().DrainAsyncWithTimeout(remaining()))
	tctx, tcancel := context.WithTimeout(context.Background(), remaining())
	stage("torrent engine", a.Server.Downloads().ShutdownBuiltInTorrent(tctx) == nil)
	tcancel()
	stage("downloads", a.Server.Downloads().CloseWithTimeout(remaining()))
	if len(late) > 0 {
		// The first late stage used up the time; the ones after it only had none left to be checked in.
		slog.Warn("background workers did not stop in time; exiting anyway", "timeout", workerTimeout.String(),
			"stuck_at", late[0], "not_confirmed", strings.Join(late[1:], ", "))
	}
	return len(late) == 0
}

func runWithTimeout(fn func(), d time.Duration) bool {
	done := make(chan struct{})
	go func() {
		fn()
		close(done)
	}()
	if d <= 0 {
		select {
		case <-done:
			return true
		default:
			return false
		}
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-done:
		return true
	case <-t.C:
		return false
	}
}

func waitTimeout(wg *sync.WaitGroup, d time.Duration) bool {
	return runWithTimeout(wg.Wait, d)
}
