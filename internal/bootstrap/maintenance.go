package bootstrap

import (
	"context"
	"log/slog"
	"time"

	"github.com/vibarr/vibarr/internal/backup"
)

const defaultBackgroundDrainLimit = 60 * time.Second

// quiesceForMaintenance stops every background subsystem (job worker lanes, scheduler, transcodes,
// import watch, IPTV refresh, automatic recovery, compaction, async sync/hunt, native downloads)
// and waits for them to return. If they do not stop within DrainTimeout the maintenance is refused;
// the subsystems start again atomically once the old ones have actually exited, so two copies never
// run side by side and no admission gap exists between draining and restart.
func (a *App) quiesceForMaintenance(ctx context.Context) (func(), error) {
	a.mu.Lock()
	if a.draining || a.starting {
		a.mu.Unlock()
		return nil, backup.ErrMaintenanceBusy
	}
	if !a.started {
		a.mu.Unlock()
		return func() {}, nil
	}
	cancel, parent := a.cancel, a.parent
	a.cancel = nil
	a.started = false
	a.draining = true
	a.mu.Unlock()

	limit := a.DrainTimeout
	if limit <= 0 {
		limit = defaultBackgroundDrainLimit
	}
	a.Server.Worker().Pause()
	cancel()

	drained := make(chan struct{})
	go func() {
		a.Server.Worker().Shutdown(24 * time.Hour)
		a.bg.Wait()
		if g := a.Server.VPNGuard(); g != nil {
			g.DrainCallbacks()
		}
		a.Server.DrainAsyncWork()
		a.Server.Importer().DrainAsync()
		a.Server.Connect().DrainAsync()
		_ = a.Server.Downloads().DrainForRestore(context.Background())
		close(drained)
	}()

	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case <-drained:
		a.mu.Lock()
		a.draining = false
		a.mu.Unlock()
		return func() { a.restartAfterMaintenance(parent) }, nil
	case <-timer.C:
	case <-ctx.Done():
	}
	slog.Warn("background work did not stop in time; maintenance refused", "limit", limit.String())
	go func() {
		<-drained
		a.finishDrainAndRestart(parent)
	}()
	return nil, backup.ErrMaintenanceBusy
}

// finishDrainAndRestart clears draining and transitions directly into starting/started under one
// lock acquisition so no concurrent maintenance call or Shutdown can interleave admission reopening.
func (a *App) finishDrainAndRestart(parent context.Context) {
	a.lifecycleMu.Lock()
	defer a.lifecycleMu.Unlock()

	a.mu.Lock()
	a.draining = false
	if a.stopped || a.started || a.starting || parent == nil || parent.Err() != nil {
		a.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(parent)
	a.cancel = cancel
	a.started = true
	a.starting = true
	a.mu.Unlock()

	defer func() {
		a.mu.Lock()
		a.starting = false
		a.mu.Unlock()
	}()

	if g := a.Server.VPNGuard(); g != nil {
		g.ResumeCallbacks()
	}
	a.Server.ResumeAsyncWork()
	a.Server.Connect().ResumeAsync()
	a.Server.Importer().ResumeAsync()
	a.Server.Downloads().ResumeAfterRestore()
	a.Server.Worker().Resume()
	a.startBackground(ctx)
}

// restartAfterMaintenance starts background work again under a fresh lifecycle context, unless
// the app is shutting down.
func (a *App) restartAfterMaintenance(parent context.Context) {
	a.lifecycleMu.Lock()
	defer a.lifecycleMu.Unlock()

	a.mu.Lock()
	if a.stopped || a.started || a.starting || a.draining || parent == nil || parent.Err() != nil {
		a.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(parent)
	a.cancel = cancel
	a.started = true
	a.starting = true
	a.mu.Unlock()

	defer func() {
		a.mu.Lock()
		a.starting = false
		a.mu.Unlock()
	}()

	if g := a.Server.VPNGuard(); g != nil {
		g.ResumeCallbacks()
	}
	a.Server.ResumeAsyncWork()
	a.Server.Connect().ResumeAsync()
	a.Server.Importer().ResumeAsync()
	a.Server.Downloads().ResumeAfterRestore()
	a.Server.Worker().Resume()
	a.startBackground(ctx)
}
