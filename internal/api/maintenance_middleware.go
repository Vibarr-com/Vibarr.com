package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/vibarr/vibarr/internal/backup"
)

const (
	maintenanceRetryAfter     = "5"
	defaultRequestDrainLimit  = 30 * time.Second
	restoreRoutePath          = "/api/v1/system/backups/restore"
	maintenanceRejectedDetail = "Vibarr is restoring a backup. Try again in a few seconds."
	recoveryRejectedDetail    = "A backup restore did not finish cleanly. Restart Vibarr to complete recovery before making changes."
)

// ErrMaintenanceActive is returned when exclusive maintenance is requested while it already runs.
var ErrMaintenanceActive = errors.New("another maintenance operation is already running")

// MaintenanceGate lets one exclusive operation (a restore) run with no other writer active. It
// counts in-flight mutating requests; once exclusive mode starts, new ones get 503 + Retry-After
// and the operation waits, up to a limit, for the counted ones to finish. The zero value is ready.
type MaintenanceGate struct {
	mu             sync.Mutex
	inflight       int
	exclusive      bool
	recoveryLocked bool
	recoveryReason string
	drained        chan struct{}
	streamStop     chan struct{}
	streamsClosed  bool

	// DrainTimeout bounds the wait for in-flight requests; 0 means 30 seconds.
	DrainTimeout time.Duration
	// quiesce stops background work and returns a func that starts it again.
	quiesce func(ctx context.Context) (resume func(), err error)
}

// StreamStopCh returns a channel that closes as soon as exclusive maintenance or recovery begins,
// allowing long-lived event and player streams to exit promptly without blocking the drain barrier.
func (g *MaintenanceGate) StreamStopCh() <-chan struct{} {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.exclusive || g.recoveryLocked || g.streamsClosed {
		ch := make(chan struct{})
		close(ch)
		return ch
	}
	if g.streamStop == nil {
		g.streamStop = make(chan struct{})
	}
	return g.streamStop
}

// StopStreams ends every open event, log and player stream for good. Shutdown calls it first: a stream
// never ends by itself, so waiting on one only delays the exit.
func (g *MaintenanceGate) StopStreams() {
	g.mu.Lock()
	g.streamsClosed = true
	if g.streamStop != nil {
		close(g.streamStop)
		g.streamStop = nil
	}
	g.mu.Unlock()
}

// TryBeginOp accounts for a finite internal operation (such as an SSE auth revalidation or replay
// query) under the maintenance drain barrier. Returns (release, true) if admitted, or (nil, false)
// if exclusive maintenance or recovery is active.
func (g *MaintenanceGate) TryBeginOp() (func(), bool) {
	if !g.enter() {
		return nil, false
	}
	var once sync.Once
	return func() { once.Do(g.leave) }, true
}

// LockForRecovery keeps exclusive maintenance active until process restart so ordinary HTTP
// writers and background jobs never run against partially restored runtime state.
func (g *MaintenanceGate) LockForRecovery(reason string) {
	g.mu.Lock()
	g.recoveryLocked = true
	g.exclusive = true
	g.recoveryReason = reason
	if g.streamStop != nil {
		close(g.streamStop)
		g.streamStop = nil
	}
	g.mu.Unlock()
}

// RecoveryLocked reports whether a post-swap restore failure has locked writes until restart.
func (g *MaintenanceGate) RecoveryLocked() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.recoveryLocked
}

// SetQuiesce installs the hook that stops and restarts background work around exclusive mode.
func (g *MaintenanceGate) SetQuiesce(fn func(ctx context.Context) (resume func(), err error)) {
	g.mu.Lock()
	g.quiesce = fn
	g.mu.Unlock()
}

// Active reports whether exclusive maintenance is running.
func (g *MaintenanceGate) Active() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.exclusive
}

func isMutatingMethod(m string) bool {
	return m != http.MethodGet && m != http.MethodHead && m != http.MethodOptions
}

func (g *MaintenanceGate) enter() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.exclusive {
		return false
	}
	g.inflight++
	return true
}

func (g *MaintenanceGate) leave() {
	g.mu.Lock()
	g.inflight--
	if g.inflight == 0 && g.drained != nil {
		close(g.drained)
		g.drained = nil
	}
	g.mu.Unlock()
}

func isMaintenanceSafeRead(r *http.Request) bool {
	if isMutatingMethod(r.Method) {
		return false
	}
	p := r.URL.Path
	if !strings.HasPrefix(p, "/api/") {
		return true
	}
	return p == "/api/v1/health"
}

func isLongLivedReadStream(r *http.Request) bool {
	if isMutatingMethod(r.Method) {
		return false
	}
	p := r.URL.Path
	return p == "/api/v1/events" || p == "/api/v1/system/logs/stream"
}

// isPlayerStream reports whether a request can stay open as long as somebody watches or listens.
func isPlayerStream(r *http.Request) bool {
	if isMutatingMethod(r.Method) {
		return false
	}
	p := r.URL.Path
	switch p {
	case "/api/v1/player/stream", "/api/v1/player/download", "/api/v1/player/cast/stream", "/api/v1/player/external-stream", "/api/v1/player/transcode",
		"/api/v1/player/theme-audio", "/api/v1/watch/v1/stream", "/api/v1/watch/v1/remux",
		"/api/v1/exchange/v1/stream", "/api/v1/desktop/browser/session/ws":
		return true
	}
	for _, prefix := range []string{
		"/api/v1/player/hls/", "/api/v1/watch/v1/hls/", "/api/v1/player/iptv/stream/",
		"/api/v1/iptv/export/stream/", "/api/v1/discover/theme-audio/",
	} {
		if strings.HasPrefix(p, prefix) {
			return true
		}
	}
	if strings.HasPrefix(p, "/api/v1/ondemand/sessions/") {
		return strings.HasSuffix(p, "/stream") || strings.HasSuffix(p, "/fmp4")
	}
	return strings.HasSuffix(p, "/stream") &&
		(strings.HasPrefix(p, "/api/v1/player/iptv/logical/") || strings.HasPrefix(p, "/api/v1/exchange/peers/"))
}

// endWithMaintenance ends a player stream as soon as exclusive maintenance begins. The request
// stays counted until its handler returns, so nothing it does can overlap the exclusive work.
// The caller must run done before its own handler returns.
func (g *MaintenanceGate) endWithMaintenance(w http.ResponseWriter, r *http.Request) (_ *http.Request, done func()) {
	stop := g.StreamStopCh()
	ctx, cancel := context.WithCancel(r.Context())
	returned, exited := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(exited)
		select {
		case <-returned:
			return
		case <-stop:
		}
		// A paused player leaves the handler blocked in a write, which only a deadline ends. It
		// comes before the cancel so a cut stream never looks like a finished one, and is repeated
		// because taking over a connection for a WebSocket clears it.
		rc := http.NewResponseController(w)
		again := time.NewTicker(100 * time.Millisecond)
		defer again.Stop()
		for {
			_ = rc.SetWriteDeadline(time.Now())
			_ = rc.SetReadDeadline(time.Now())
			cancel()
			select {
			case <-returned:
				return
			case <-again.C:
			}
		}
	}()
	return r.WithContext(ctx), func() {
		close(returned)
		<-exited
		cancel()
	}
}

type gateOpReleaseKey struct{}

// releaseGateOp releases the initial request-level maintenance count early (used by long-lived SSE
// streams once initial authentication and replay DB queries have finished, and by the winning
// restore handler right before entering exclusive maintenance). Safe to call multiple times or
// when no middleware count is attached.
func releaseGateOp(ctx context.Context) {
	if fn, ok := ctx.Value(gateOpReleaseKey{}).(func()); ok && fn != nil {
		fn()
	}
}

// Wrap counts in-flight API requests and rejects them while exclusive maintenance or restart
// recovery is active. Only static assets and strictly side-effect-free health probes bypass
// the gate, so no side-effecting GET/HEAD endpoint, initial SSE authentication, or competing
// restore authentication can touch the database during exclusive maintenance or recovery.
// Long-lived SSE handlers and the winning restore handler release their initial request count via
// releaseGateOp(r.Context()) once initial auth/DB setup finishes, before entering a long-lived
// stream loop or calling MaintenanceGate.Begin. Player streams stay counted and are ended instead.
func (g *MaintenanceGate) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isMaintenanceSafeRead(r) {
			next.ServeHTTP(w, r)
			return
		}
		if g.RecoveryLocked() {
			w.Header().Set("Retry-After", maintenanceRetryAfter)
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{
				"detail": recoveryRejectedDetail,
				"code":   "recovery_required",
			})
			return
		}
		doneOp, ok := g.TryBeginOp()
		if !ok {
			w.Header().Set("Retry-After", maintenanceRetryAfter)
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{
				"detail": maintenanceRejectedDetail,
				"code":   "maintenance",
			})
			return
		}
		defer doneOp()
		if isLongLivedReadStream(r) || (r.URL.Path == restoreRoutePath && r.Method == http.MethodPost) {
			r = r.WithContext(context.WithValue(r.Context(), gateOpReleaseKey{}, doneOp))
		}
		if isPlayerStream(r) {
			var done func()
			r, done = g.endWithMaintenance(w, r)
			defer done()
		}
		next.ServeHTTP(w, r)
	})
}

// Begin enters exclusive mode: new mutating requests are rejected at once, in-flight ones are
// waited for, then background work is stopped. If either does not finish in time, everything is
// resumed and backup.ErrMaintenanceBusy is returned. The returned release resumes all of it.
func (g *MaintenanceGate) Begin(ctx context.Context) (release func(), err error) {
	g.mu.Lock()
	if g.recoveryLocked {
		g.mu.Unlock()
		return nil, backup.ErrMaintenanceBusy
	}
	if g.exclusive {
		g.mu.Unlock()
		return nil, ErrMaintenanceActive
	}
	g.exclusive = true
	if g.streamStop != nil {
		close(g.streamStop)
		g.streamStop = nil
	}
	var wait chan struct{}
	if g.inflight > 0 {
		wait = make(chan struct{})
		g.drained = wait
	}
	limit := g.DrainTimeout
	if limit <= 0 {
		limit = defaultRequestDrainLimit
	}
	quiesce := g.quiesce
	g.mu.Unlock()

	reopen := func() {
		g.mu.Lock()
		g.exclusive = false
		g.drained = nil
		g.mu.Unlock()
	}

	if wait != nil {
		timer := time.NewTimer(limit)
		select {
		case <-wait:
			timer.Stop()
		case <-timer.C:
			reopen()
			return nil, backup.ErrMaintenanceBusy
		case <-ctx.Done():
			timer.Stop()
			reopen()
			return nil, ctx.Err()
		}
	}

	resume := func() {}
	if quiesce != nil {
		r, qerr := quiesce(ctx)
		if qerr != nil {
			reopen()
			if errors.Is(qerr, backup.ErrMaintenanceBusy) {
				return nil, qerr
			}
			return nil, errors.Join(backup.ErrMaintenanceBusy, qerr)
		}
		if r != nil {
			resume = r
		}
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			if g.RecoveryLocked() {
				return
			}
			resume()
			reopen()
		})
	}, nil
}

// Maintenance returns the server's maintenance gate.
func (s *Server) Maintenance() *MaintenanceGate { return &s.maint }

// enterRestoreMaintenance is the exclusive section used by restore. Without an installed quiesce
// hook (tests, embedded use) it falls back to pausing the job worker.
func (s *Server) enterRestoreMaintenance(ctx context.Context) (func(), error) {
	g := &s.maint
	g.mu.Lock()
	hasHook := g.quiesce != nil
	g.mu.Unlock()
	release, err := g.Begin(ctx)
	if err != nil {
		return nil, err
	}
	if hasHook || s.worker == nil {
		return release, nil
	}
	s.worker.Pause()
	return func() {
		if g.RecoveryLocked() {
			return
		}
		s.worker.Resume()
		release()
	}, nil
}
