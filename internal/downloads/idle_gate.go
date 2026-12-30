package downloads

import (
	"context"
	"errors"
	"fmt"
)

func (e *nativeUsenetEngine) isRestored() bool {
	if e == nil {
		return false
	}
	e.mu.Lock()
	r := e.restored
	e.mu.Unlock()
	return r
}

func (e *nativeUsenetEngine) isRunning() bool {
	if e == nil {
		return false
	}
	e.mu.Lock()
	r := e.running
	e.mu.Unlock()
	return r
}

// NativeEngineRestored reports whether the built-in Usenet engine has been initialized from Staging.
func (s *Service) NativeEngineRestored() bool {
	return s != nil && s.native != nil && s.native.isRestored()
}

// NativeEngineRunning reports whether the built-in Usenet background download loop is currently running.
func (s *Service) NativeEngineRunning() bool {
	return s != nil && s.native != nil && s.native.isRunning()
}

// HasEnabledNativeUsenet reports whether Usenet is allowed by workspace policy and at least one
// enabled built-in Usenet client is configured. When false, Vibarr avoids touching Staging or
// allocating native Usenet queue state on boot and periodic sweeps.
func (s *Service) HasEnabledNativeUsenet(ctx context.Context) bool {
	if s == nil || s.db == nil || s.db.Main == nil {
		return false
	}
	if s.ProtocolAllowed(ctx, "nzb") != nil {
		return false
	}
	var count int
	if err := s.db.ReadMain().QueryRowContext(ctx,
		"SELECT COUNT(*) FROM download_clients WHERE kind = 'vibarr_usenet' AND enabled = 1",
	).Scan(&count); err != nil {
		return false
	}
	return count > 0
}

// HasEnabledDownloadClients reports whether at least one download client of any type is enabled.
func (s *Service) HasEnabledDownloadClients(ctx context.Context) bool {
	if s == nil || s.db == nil || s.db.Main == nil {
		return false
	}
	var count int
	if err := s.db.ReadMain().QueryRowContext(ctx,
		"SELECT COUNT(*) FROM download_clients WHERE enabled = 1",
	).Scan(&count); err != nil {
		return false
	}
	return count > 0
}

// RestoreNativeQueueIfEnabled restores unfinished built-in Usenet jobs on boot only when
// built-in Usenet is configured and enabled, keeping NZB completely dormant otherwise.
func (s *Service) RestoreNativeQueueIfEnabled(ctx context.Context) bool {
	if !s.HasEnabledNativeUsenet(ctx) {
		return false
	}
	s.RestoreNativeQueue(ctx)
	return true
}

// DrainForRestore stops any active native Usenet worker loop, waits until it has actually
// exited (or ctx is canceled), flushes in-flight job checkpoints, and clears in-memory queue
// state while keeping the engine stopped (dormant) until ResumeAfterRestore is explicitly
// called after maintenance completes. If ctx expires while the worker is still running,
// loopDone remains intact and an error is returned.
func (s *Service) DrainForRestore(ctx context.Context) error {
	if s == nil || s.native == nil {
		return nil
	}
	e := s.native
	if !e.closeWithContext(ctx) {
		if cerr := ctx.Err(); cerr != nil {
			return fmt.Errorf("native download worker did not stop in time: %w", cerr)
		}
		return errors.New("native download worker did not stop cleanly")
	}
	e.mu.Lock()
	// Keep e.stopped = true until ResumeAfterRestore so polling or lazy Restore() calls
	// cannot restart the native engine during maintenance or recovery lock.
	e.stopped = true
	e.running = false
	e.restored = false
	e.queue = nil
	e.completed = nil
	e.loopDone = nil
	e.mu.Unlock()
	return nil
}

// ResumeAfterRestore lifts the maintenance stop barrier on the native Usenet engine so
// authorized startup/resumption can initialize and process jobs again.
func (s *Service) ResumeAfterRestore() {
	if s == nil || s.native == nil {
		return
	}
	e := s.native
	e.mu.Lock()
	if e.stopped && e.loopDone == nil {
		e.stopped = false
		e.running = false
		e.restored = false
		e.stopCh = make(chan struct{})
	}
	e.mu.Unlock()
}
