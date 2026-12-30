package api

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/backup"
)

// startGatedRequest opens a request against a gate-wrapped handler and leaves its body unread,
// the way a paused player does. It returns once the handler is running.
func startGatedRequest(t *testing.T, g *MaintenanceGate, path string, handler http.HandlerFunc) (ended <-chan struct{}) {
	t.Helper()
	started, done := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(g.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		close(started)
		handler(w, r)
	})))
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = conn.Close()
		srv.Close()
	})
	if _, err := conn.Write([]byte("GET " + path + " HTTP/1.1\r\nHost: vibarr\r\n\r\n")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("request never reached the handler")
	}
	return done
}

func TestRestoreEndsOpenPlayerStreams(t *testing.T) {
	// A film sent to a player that stopped reading: the handler sits in a blocked write.
	pausedFilm := func(w http.ResponseWriter, _ *http.Request) {
		buf := make([]byte, 1<<20)
		for {
			if _, err := w.Write(buf); err != nil {
				return
			}
		}
	}
	// Live TV or a transcode waiting for its source: only the request context ends it.
	waitingSource := func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }
	// A WebSocket: the handler sits in a read on the taken-over connection.
	socket := func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		defer conn.Close()
		_, _ = conn.Read(make([]byte, 1))
	}
	for _, tc := range []struct {
		path    string
		handler http.HandlerFunc
	}{
		{"/api/v1/player/stream?path=x.mkv", pausedFilm},
		{"/api/v1/player/theme-audio?title_id=1", pausedFilm},
		{"/api/v1/discover/theme-audio/movie/1", pausedFilm},
		{"/api/v1/player/cast/stream", pausedFilm},
		{"/api/v1/player/transcode", waitingSource},
		{"/api/v1/player/hls/abc/seg1.m4s", waitingSource},
		{"/api/v1/player/iptv/stream/7", waitingSource},
		{"/api/v1/player/iptv/logical/7/stream", waitingSource},
		{"/api/v1/iptv/export/stream/channel/7", waitingSource},
		{"/api/v1/iptv/export/stream/logical/7", waitingSource},
		{"/api/v1/watch/v1/stream", pausedFilm},
		{"/api/v1/watch/v1/remux", waitingSource},
		{"/api/v1/watch/v1/hls/abc/seg1.m4s", waitingSource},
		{"/api/v1/ondemand/sessions/abc/stream", waitingSource},
		{"/api/v1/ondemand/sessions/abc/fmp4", waitingSource},
		{"/api/v1/exchange/v1/stream", pausedFilm},
		{"/api/v1/exchange/peers/3/stream", waitingSource},
		{"/api/v1/desktop/browser/session/ws", socket},
	} {
		t.Run(tc.path, func(t *testing.T) {
			g := &MaintenanceGate{DrainTimeout: 3 * time.Second}
			ended := startGatedRequest(t, g, tc.path, tc.handler)
			release, err := g.Begin(context.Background())
			if err != nil {
				t.Fatalf("an open player stream blocked the restore: %v", err)
			}
			defer release()
			select {
			case <-ended:
			default:
				t.Fatal("the restore started while the stream handler was still running")
			}
		})
	}
}

func TestRestoreStillWaitsForOrdinaryReads(t *testing.T) {
	g := &MaintenanceGate{DrainTimeout: 150 * time.Millisecond}
	finish, cut := make(chan struct{}), make(chan bool, 1)
	ended := startGatedRequest(t, g, "/api/v1/titles", func(_ http.ResponseWriter, r *http.Request) {
		<-finish
		cut <- r.Context().Err() != nil
	})
	if _, err := g.Begin(context.Background()); !errors.Is(err, backup.ErrMaintenanceBusy) {
		t.Fatalf("Begin with a running request = %v, want busy", err)
	}
	close(finish)
	<-ended
	if <-cut {
		t.Fatal("an ordinary request was cut off by the restore")
	}
}
