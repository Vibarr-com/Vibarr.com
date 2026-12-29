package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestStopHTTPEndsLongLivedResponsesWithinTheBudget(t *testing.T) {
	baseCtx, cancelRequests := context.WithCancel(context.Background())
	defer cancelRequests()

	streamEnded := make(chan struct{})
	mux := http.NewServeMux()
	// Behaves like a live event stream: it ends only when its request context does.
	mux.HandleFunc("/events", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		close(streamEnded)
	})
	// Behaves like a file download that ignores its context and never finishes.
	release := make(chan struct{})
	defer close(release)
	mux.HandleFunc("/stuck", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-release
	})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: mux, BaseContext: func(net.Listener) context.Context { return baseCtx }}
	go func() { _ = srv.Serve(ln) }()

	open := func(path string) *http.Response {
		t.Helper()
		resp, err := http.Get("http://" + ln.Addr().String() + path)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	events := open("/events")
	defer events.Body.Close()
	stuck := open("/stuck")
	defer stuck.Body.Close()

	start := time.Now()
	stopHTTP(srv, cancelRequests, 50*time.Millisecond, 400*time.Millisecond)
	elapsed := time.Since(start)

	if elapsed > 2*time.Second {
		t.Fatalf("shutdown took %v with two open responses; it must not wait for them", elapsed)
	}
	select {
	case <-streamEnded:
	case <-time.After(2 * time.Second):
		t.Fatal("the event stream was not told to stop")
	}
	if _, err := io.ReadAll(stuck.Body); err == nil {
		t.Fatal("the stuck response should have been closed by the server")
	}
}

func TestShutdownBudgetFitsTheDefaultContainerStopWindow(t *testing.T) {
	const containerStopWindow = 10 * time.Second
	if shutdownBudget > containerStopWindow-time.Second {
		t.Fatalf("worst-case shutdown %v leaves no margin inside %v", shutdownBudget, containerStopWindow)
	}
	for _, stage := range []time.Duration{httpStopTimeout, workerStopTimeout} {
		if stage > shutdownBudget-2*time.Second {
			t.Fatalf("a %v stage leaves the database under 2 s of the %v budget", stage, shutdownBudget)
		}
	}
	if requestGrace >= httpStopTimeout {
		t.Fatalf("long-lived requests must be stopped before the drain timeout")
	}
}

func TestClosingTheTerminalWindowStopsCleanly(t *testing.T) {
	has := func(list []os.Signal, sig os.Signal) bool {
		for _, s := range list {
			if s == sig {
				return true
			}
		}
		return false
	}
	got := stopSignals(func(os.Signal) bool { return false })
	for _, sig := range []os.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		if !has(got, sig) {
			t.Fatalf("stop signals %v are missing %v", got, sig)
		}
	}
	if has(stopSignals(func(s os.Signal) bool { return s == syscall.SIGHUP }), syscall.SIGHUP) {
		t.Fatal("a hangup that was ignored at start (nohup) must stay ignored")
	}
}

func TestShutdownFlushesTheDatabaseAfterIntakeAndReleasesTheFolderLast(t *testing.T) {
	var mu sync.Mutex
	var order []string
	note := func(s string) {
		mu.Lock()
		order = append(order, s)
		mu.Unlock()
	}
	httpDone := make(chan struct{})
	rep := runShutdown(shutdownSteps{
		stopWorkers: func(time.Duration) bool {
			<-httpDone
			time.Sleep(30 * time.Millisecond)
			note("workers")
			return true
		},
		stopHTTP:    func() { note("http"); close(httpDone) },
		closeDB:     func() error { note("database"); return nil },
		releaseLock: func() { note("lock") },
	}, time.Second, 2*time.Second)

	if len(rep.Late) != 0 {
		t.Fatalf("nothing was slow, yet these were reported late: %v", rep.Late)
	}
	want := []string{"http", "workers", "database", "lock"}
	if strings.Join(order, ",") != strings.Join(want, ",") {
		t.Fatalf("stage order %v, want %v", order, want)
	}
	if rep.Workers < 30*time.Millisecond || rep.Total < rep.Workers {
		t.Fatalf("stage timings were not recorded: %+v", rep)
	}
}

func TestShutdownDoesNotWaitForADatabaseCloseThatHangs(t *testing.T) {
	hang := make(chan struct{})
	defer close(hang)
	released := false
	start := time.Now()
	rep := runShutdown(shutdownSteps{
		stopWorkers: func(time.Duration) bool { return true },
		stopHTTP:    func() {},
		closeDB:     func() error { <-hang; return nil },
		releaseLock: func() { released = true },
	}, 100*time.Millisecond, 400*time.Millisecond)

	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("shutdown took %v with a 400 ms budget", elapsed)
	}
	if strings.Join(rep.Late, ",") != "database" {
		t.Fatalf("late stages %v, want only the database", rep.Late)
	}
	if released {
		t.Fatal("the folder must stay locked until the process is gone while the database is still closing")
	}
}

func TestShutdownDoesNotWaitForBackgroundWorkThatHangs(t *testing.T) {
	hang := make(chan struct{})
	defer close(hang)
	dbClosed := false
	start := time.Now()
	rep := runShutdown(shutdownSteps{
		stopWorkers: func(time.Duration) bool { <-hang; return true },
		stopHTTP:    func() {},
		closeDB:     func() error { dbClosed = true; return nil },
		releaseLock: func() {},
	}, 100*time.Millisecond, 2*time.Second)

	if elapsed := time.Since(start); elapsed > 1500*time.Millisecond {
		t.Fatalf("shutdown waited %v for background work that had 100 ms", elapsed)
	}
	if strings.Join(rep.Late, ",") != "background work" {
		t.Fatalf("late stages %v, want only background work", rep.Late)
	}
	if !dbClosed {
		t.Fatal("the database must still be flushed when background work is late")
	}
}

func TestStopHTTPDoesNotWaitOutTheDrainForAPlayerThatStoppedReading(t *testing.T) {
	baseCtx, cancelRequests := context.WithCancel(context.Background())
	defer cancelRequests()

	// Behaves like direct play: it keeps writing the file and never looks at its context.
	handlerDone := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("/video", func(w http.ResponseWriter, r *http.Request) {
		defer close(handlerDone)
		chunk := make([]byte, 64<<10)
		for {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{
		Handler:     endStalledResponsesOnStop(baseCtx, mux),
		BaseContext: func(net.Listener) context.Context { return baseCtx },
	}
	go func() { _ = srv.Serve(ln) }()

	// The player asks for the file and then reads nothing, so the server's writes back up.
	player, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer player.Close()
	if _, err := io.WriteString(player, "GET /video HTTP/1.1\r\nHost: vibarr\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)

	const drain = 8 * time.Second
	start := time.Now()
	stopHTTP(srv, cancelRequests, 100*time.Millisecond, drain)
	elapsed := time.Since(start)

	if elapsed > drain/2 {
		t.Fatalf("shutdown took %v: it waited out the drain for a response nobody was reading", elapsed)
	}
	select {
	case <-handlerDone:
	case <-time.After(2 * time.Second):
		t.Fatal("the stalled response was never ended")
	}
}

func TestShutdownBackstopExitsWhenTheBudgetIsSpentAndNotBefore(t *testing.T) {
	exited := make(chan int, 1)
	cancel := forceExitAfter(50*time.Millisecond, func(code int) { exited <- code })
	defer cancel()
	select {
	case code := <-exited:
		if code == 0 {
			t.Fatal("a forced exit must not look like a clean one")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the process would have stayed up after its shutdown budget")
	}

	finished := forceExitAfter(100*time.Millisecond, func(int) { t.Error("exit was forced after a shutdown that finished in time") })
	finished()
	time.Sleep(300 * time.Millisecond)

	if limit := shutdownBudget + 500*time.Millisecond; limit >= 10*time.Second {
		t.Fatalf("the backstop at %v comes after a container runtime's kill", limit)
	}
}
