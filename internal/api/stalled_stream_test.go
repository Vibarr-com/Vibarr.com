package api_test

import (
	"bufio"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/api"
	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
)

// A browser that keeps the connection open but stops reading must not hold its event stream,
// subscription and stream place forever.
func TestEventStreamEndsWhenClientStopsReading(t *testing.T) {
	restore := api.SetSSEWriteTimeoutForTest(300 * time.Millisecond)
	defer restore()
	dir := t.TempDir()
	cfg := &config.Config{Host: "127.0.0.1", Port: 9705, ConfigDir: dir}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	authSvc := auth.NewService(dbm, 168)
	bus := events.NewBus(dbm)
	srv := api.NewServer(cfg, dbm, authSvc, bus, jobs.NewQueue(dbm))
	ctx := context.Background()
	owner, err := authSvc.CreateOwner(ctx, "owner", "ownerpass123")
	if err != nil {
		t.Fatal(err)
	}
	tok, err := authSvc.CreateSession(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer func() { ts.CloseClientConnections(); ts.Close() }()
	addr := strings.TrimPrefix(ts.URL, "http://")

	conn, err := net.DialTimeout("tcp", addr, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.SetReadBuffer(4096)
	}
	_, _ = conn.Write([]byte("GET /api/v1/events HTTP/1.1\r\nHost: " + addr + "\r\nAccept: text/event-stream\r\nCookie: " + auth.SessionCookieName + "=" + tok + "\r\n\r\n"))
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReaderSize(conn, 512), nil)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("open stream: %v %v", resp, err)
	}

	big := strings.Repeat("x", 64<<10)
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if bus.SubscriberCount() == 0 {
			return
		}
		bus.PublishEphemeral("transcode.progress", map[string]any{"pad": big}, "", "")
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("stream to a client that stopped reading was still open after 15s (%d subscribers)", bus.SubscriberCount())
}
