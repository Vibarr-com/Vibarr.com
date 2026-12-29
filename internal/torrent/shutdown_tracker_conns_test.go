package torrent

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// Shutting the engine down must not leave its tracker connections open.
func TestShutdownClosesIdleTrackerConnections(t *testing.T) {
	var opened, closed atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("d8:intervali1800e5:peers0:e"))
	}))
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		switch s {
		case http.StateNew:
			opened.Add(1)
		case http.StateClosed:
			closed.Add(1)
		}
	}
	srv.Start()
	defer srv.Close()

	e := newTestEngine(t, nil)
	tr := newTorrent(e.Engine, InfoHash{4, 5, 6})
	tr.trackers = []string{srv.URL + "/announce"}
	if _, ok := tr.announceAll(context.Background(), "started"); !ok {
		t.Fatal("the announce failed")
	}
	if opened.Load() == 0 || closed.Load() != 0 {
		t.Fatalf("expected one idle tracker connection, opened=%d closed=%d", opened.Load(), closed.Load())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := e.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, "the tracker connection to close", func() bool {
		return closed.Load() == opened.Load()
	})
}
