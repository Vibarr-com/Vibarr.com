package api_test

import (
	"bufio"
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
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

// SSE must open immediately with proxy-safe headers, replay missed events exactly once,
// and clean up its bus subscription when the client disconnects.
func TestSSEProxySafeHeadersReplayAndCleanup(t *testing.T) {
	dir := t.TempDir()
	cfg, err := config.Load("127.0.0.1", 9705, dir)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	bus := events.NewBus(dbm)
	srv := api.NewServer(cfg, dbm, auth.NewService(dbm, 168), bus, jobs.NewQueue(dbm))
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	setup, err := http.Post(ts.URL+"/api/v1/auth/setup", "application/json", bytes.NewBufferString(`{"setup_token":"api-tests-setup-token","username":"owner","password":"StrongPassword!1"}`))
	if err != nil || setup.StatusCode != http.StatusCreated {
		t.Fatalf("setup failed: %v", err)
	}
	cookies := setup.Cookies()
	setup.Body.Close()

	ctx := context.Background()
	first, _ := bus.Publish(ctx, "test.first", nil, "", "")
	missed, _ := bus.Publish(ctx, "test.missed", nil, "", "")

	reqCtx, cancelReq := context.WithCancel(ctx)
	req, _ := http.NewRequestWithContext(reqCtx, http.MethodGet, ts.URL+"/api/v1/events", nil)
	req.Header.Set("Last-Event-ID", strconv.FormatInt(first.ID, 10))
	for _, c := range cookies {
		req.AddCookie(c)
	}
	start := time.Now()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET events: %v", err)
	}
	defer resp.Body.Close()
	if time.Since(start) > 3*time.Second {
		t.Fatalf("SSE headers were not flushed immediately")
	}
	if got := resp.Header.Get("X-Accel-Buffering"); got != "no" {
		t.Fatalf("X-Accel-Buffering = %q", got)
	}
	if got := resp.Header.Get("Cache-Control"); !strings.Contains(got, "no-cache") {
		t.Fatalf("Cache-Control = %q", got)
	}
	if got := resp.Header.Get("Content-Type"); got != "text/event-stream" {
		t.Fatalf("Content-Type = %q", got)
	}

	lines := make(chan string, 64)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()
	waitFor := func(want string) {
		t.Helper()
		deadline := time.After(5 * time.Second)
		for {
			select {
			case l, ok := <-lines:
				if !ok {
					t.Fatalf("stream closed before %q", want)
				}
				if l == want {
					return
				}
				if want == "event: test.live" && l == "event: test.missed" {
					t.Fatalf("replayed event delivered twice")
				}
			case <-deadline:
				t.Fatalf("timed out waiting for %q", want)
			}
		}
	}
	waitFor(": connected")
	waitFor("id: " + strconv.FormatInt(missed.ID, 10))
	waitFor("event: test.missed")
	_, _ = bus.Publish(ctx, "test.live", nil, "", "")
	waitFor("event: test.live")

	cancelReq()
	// Disconnect must remove the subscription; a slow/absent consumer must never block Publish.
	deadline := time.Now().Add(3 * time.Second)
	for {
		done := make(chan struct{})
		go func() {
			for i := 0; i < 500; i++ {
				_, _ = bus.Publish(ctx, "test.flood", nil, "", "")
			}
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatalf("Publish blocked on a gone SSE consumer")
		}
		if bus.SubscriberCount() == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("SSE subscription leaked after disconnect: %d", bus.SubscriberCount())
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestSSEReplayRecoversMoreThanOnePageWithoutDrops(t *testing.T) {
	dir := t.TempDir()
	cfg, err := config.Load("127.0.0.1", 9705, dir)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	bus := events.NewBus(dbm)
	srv := api.NewServer(cfg, dbm, auth.NewService(dbm, 168), bus, jobs.NewQueue(dbm))
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	setup, err := http.Post(ts.URL+"/api/v1/auth/setup", "application/json", bytes.NewBufferString(`{"setup_token":"api-tests-setup-token","username":"owner","password":"StrongPassword!1"}`))
	if err != nil || setup.StatusCode != http.StatusCreated {
		t.Fatalf("setup failed: %v", err)
	}
	cookies := setup.Cookies()
	setup.Body.Close()

	ctx := context.Background()
	anchor, err := bus.Publish(ctx, "test.anchor", nil, "", "")
	if err != nil {
		t.Fatalf("publish anchor: %v", err)
	}

	const burstCount = 260
	expectedIDs := make([]int64, 0, burstCount)
	for i := 0; i < burstCount; i++ {
		ev, err := bus.Publish(ctx, "test.burst", map[string]any{"n": i}, "", "")
		if err != nil {
			t.Fatalf("publish burst %d: %v", i, err)
		}
		expectedIDs = append(expectedIDs, ev.ID)
	}

	reqCtx, cancelReq := context.WithCancel(ctx)
	defer cancelReq()
	req, _ := http.NewRequestWithContext(reqCtx, http.MethodGet, ts.URL+"/api/v1/events", nil)
	req.Header.Set("Last-Event-ID", strconv.FormatInt(anchor.ID, 10))
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET events: %v", err)
	}
	defer resp.Body.Close()

	gotIDs := make([]int64, 0, burstCount)
	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			line := sc.Text()
			if strings.HasPrefix(line, "id: ") {
				if id, err := strconv.ParseInt(strings.TrimPrefix(line, "id: "), 10, 64); err == nil {
					gotIDs = append(gotIDs, id)
					if len(gotIDs) == burstCount {
						cancelReq()
						return
					}
				}
			}
		}
	}()

	select {
	case <-doneCh:
	case <-time.After(8 * time.Second):
		cancelReq()
		t.Fatalf("timed out waiting for %d replayed events; received %d", burstCount, len(gotIDs))
	}

	if len(gotIDs) != len(expectedIDs) {
		t.Fatalf("replayed %d events, want %d", len(gotIDs), len(expectedIDs))
	}
	for i := range expectedIDs {
		if gotIDs[i] != expectedIDs[i] {
			t.Fatalf("replayed[%d] = %d, want %d", i, gotIDs[i], expectedIDs[i])
		}
	}
}

func TestSSEReplayQueryFallbackAndReservedBaseURL(t *testing.T) {
	for _, bad := range []string{"/api", "/api/", "/api/v1", "/API/test", "/ping", "/PING/"} {
		if _, err := api.NormalizeBaseURL(bad); err == nil {
			t.Fatalf("NormalizeBaseURL(%q) succeeded, want error", bad)
		}
	}
	if got, err := api.NormalizeBaseURL("/vibarr/"); err != nil || got != "/vibarr" {
		t.Fatalf("NormalizeBaseURL(/vibarr/) = (%q, %v), want (/vibarr, nil)", got, err)
	}

	dir := t.TempDir()
	cfg, err := config.Load("127.0.0.1", 9705, dir)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	bus := events.NewBus(dbm)
	srv := api.NewServer(cfg, dbm, auth.NewService(dbm, 168), bus, jobs.NewQueue(dbm))
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	setup, err := http.Post(ts.URL+"/api/v1/auth/setup", "application/json", bytes.NewBufferString(`{"setup_token":"api-tests-setup-token","username":"owner","password":"StrongPassword!1"}`))
	if err != nil || setup.StatusCode != http.StatusCreated {
		t.Fatalf("setup failed: %v", err)
	}
	cookies := setup.Cookies()
	setup.Body.Close()

	ctx := context.Background()
	first, _ := bus.Publish(ctx, "test.first", nil, "", "")
	missed, _ := bus.Publish(ctx, "test.missed.query", nil, "", "")

	reqCtx, cancelReq := context.WithCancel(ctx)
	defer cancelReq()
	req, _ := http.NewRequestWithContext(reqCtx, http.MethodGet, ts.URL+"/api/v1/events?last_event_id="+strconv.FormatInt(first.ID, 10), nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET events: %v", err)
	}
	defer resp.Body.Close()

	foundCh := make(chan bool, 1)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		wantID := "id: " + strconv.FormatInt(missed.ID, 10)
		for sc.Scan() {
			if sc.Text() == wantID {
				foundCh <- true
				cancelReq()
				return
			}
		}
		foundCh <- false
	}()

	select {
	case ok := <-foundCh:
		if !ok {
			t.Fatalf("missed event %d was not replayed via ?last_event_id=", missed.ID)
		}
	case <-time.After(5 * time.Second):
		cancelReq()
		t.Fatalf("timed out waiting for ?last_event_id= replay")
	}
}
