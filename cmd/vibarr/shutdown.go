package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"syscall"
	"time"
)

// Shutdown budget. A container runtime sends SIGKILL ten seconds after SIGTERM by default, and
// a killed process skips the final database checkpoint and leaves child processes behind, so
// everything below must fit inside that window with room to spare.
const (
	// requestGrace lets ordinary requests finish before the long-lived ones are told to stop.
	requestGrace = 2 * time.Second
	// httpStopTimeout bounds the wait for connections to drain before they are closed.
	httpStopTimeout = 6 * time.Second
	// workerStopTimeout bounds the wait for background lanes and their child processes.
	workerStopTimeout = 6 * time.Second
	// shutdownBudget bounds the whole exit, the final database flush included.
	shutdownBudget = 9 * time.Second
)

// A start waits this long for the settings folder: briefly when its holder looks like a running
// copy, and for a whole shutdown when the holder has said it is stopping.
const (
	lockWaitRunning  = 2 * time.Second
	lockWaitStopping = shutdownBudget + 6*time.Second
)

func lockWaitNotice(holder string, stopping bool, configDir string) string {
	if stopping {
		return fmt.Sprintf("%s is shutting down and still has the settings folder %s; waiting for it to finish...", holder, configDir)
	}
	return fmt.Sprintf("%s has the settings folder %s; checking whether it is about to stop...", holder, configDir)
}

// shutdownSteps are the stages of a clean exit.
type shutdownSteps struct {
	stopWorkers func(time.Duration) bool
	stopHTTP    func()
	closeDB     func() error
	releaseLock func()
}

// shutdownReport says how long each stage took and which ones ran out of time.
type shutdownReport struct {
	HTTP, Workers, Database, Total time.Duration
	Late                           []string
}

// runShutdown stops intake and background work together, then flushes and closes the database,
// then releases the config folder. A stage that overruns is left behind so the process still
// exits inside budget: the database is crash-safe, while an exit that is killed for being late
// leaves child processes running. After an overrun the folder is released by the exit itself.
func runShutdown(s shutdownSteps, workerTimeout, budget time.Duration) shutdownReport {
	start := time.Now()
	var rep shutdownReport

	type workerResult struct {
		ok   bool
		took time.Duration
	}
	workers := make(chan workerResult, 1)
	go func() {
		ok := s.stopWorkers(workerTimeout)
		workers <- workerResult{ok, time.Since(start)}
	}()
	s.stopHTTP()
	rep.HTTP = time.Since(start)

	workerWait := time.NewTimer(max(workerTimeout+500*time.Millisecond-time.Since(start), 50*time.Millisecond))
	select {
	case r := <-workers:
		rep.Workers = r.took
		if !r.ok {
			rep.Late = append(rep.Late, "background work")
		}
	case <-workerWait.C:
		rep.Workers = time.Since(start)
		rep.Late = append(rep.Late, "background work")
	}
	workerWait.Stop()

	dbStart := time.Now()
	closed := make(chan error, 1)
	go func() { closed <- s.closeDB() }()
	dbWait := time.NewTimer(max(budget-time.Since(start), 50*time.Millisecond))
	select {
	case <-closed:
	case <-dbWait.C:
		rep.Late = append(rep.Late, "database")
	}
	dbWait.Stop()
	rep.Database = time.Since(dbStart)

	if len(rep.Late) == 0 {
		s.releaseLock()
	}
	rep.Total = time.Since(start)
	return rep
}

// stopHTTP shuts the server down without waiting on responses that never end by themselves.
//
// Live event streams, video playback and a manual import that is copying a file stay open for
// as long as the client keeps reading. After grace, cancelRequests ends every handler that
// watches its request context and, through endStalledResponsesOnStop, every response stuck on
// a client that is not reading; whatever is still connected at timeout is closed.
func stopHTTP(srv *http.Server, cancelRequests context.CancelFunc, grace, timeout time.Duration) {
	stopLongLived := time.AfterFunc(grace, cancelRequests)
	defer stopLongLived.Stop()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		_ = srv.Close()
	}
	cancelRequests()
}

// forceExitAfter is the backstop behind runShutdown: whatever still holds the process when d has
// passed, a log write to a blocked pipe included, it exits by itself instead of being killed.
func forceExitAfter(d time.Duration, exit func(code int)) (cancel func() bool) {
	return time.AfterFunc(d, func() { exit(1) }).Stop
}

// stalledResponseGrace is how long a response may keep writing once requests are told to stop.
const stalledResponseGrace = 500 * time.Millisecond

// endStalledResponsesOnStop puts a deadline on every open response when stop is cancelled. A
// video held open by a player that is not reading ignores its request context, and would
// otherwise hold shutdown until the drain timeout closes the connection.
func endStalledResponsesOnStop(stop context.Context, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		release := context.AfterFunc(stop, func() {
			rc := http.NewResponseController(w)
			deadline := time.Now().Add(stalledResponseGrace)
			_ = rc.SetWriteDeadline(deadline)
			_ = rc.SetReadDeadline(deadline)
		})
		defer release()
		next.ServeHTTP(w, r)
	})
}

// stopSignals are the signals that start a clean shutdown. A hangup (the terminal window was
// closed) is one of them unless it was ignored at start, as nohup does.
func stopSignals(ignored func(os.Signal) bool) []os.Signal {
	sigs := []os.Signal{syscall.SIGINT, syscall.SIGTERM}
	if !ignored(syscall.SIGHUP) {
		sigs = append(sigs, syscall.SIGHUP)
	}
	return sigs
}
