package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
)

type blockingSink struct {
	gate    chan struct{}
	started atomic.Int64
	done    atomic.Int64
}

func (b *blockingSink) DispatchEvent(ctx context.Context, _ string, _ map[string]any) int {
	b.started.Add(1)
	select {
	case <-b.gate:
	case <-ctx.Done():
		return 0
	}
	b.done.Add(1)
	return 1
}

type slowCountSink struct {
	delay time.Duration
	mu    sync.Mutex
	seen  []webhookJob
	count atomic.Int64
}

func (s *slowCountSink) DispatchEvent(ctx context.Context, typ string, data map[string]any) int {
	if s.delay > 0 {
		select {
		case <-time.After(s.delay):
		case <-ctx.Done():
			return 0
		}
	}
	s.mu.Lock()
	s.seen = append(s.seen, webhookJob{typ: typ, data: data})
	s.mu.Unlock()
	s.count.Add(1)
	return 1
}

func waitUntil(t *testing.T, timeout time.Duration, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for: %s", msg)
}

func TestWebhookPumpBurstNeverBlocksSubscriber(t *testing.T) {
	sink := &blockingSink{gate: make(chan struct{})}
	e := &Engine{}
	e.SetWebhookSink(sink)

	ctx, cancel := context.WithCancel(context.Background())
	src := make(chan events.Event) // unbuffered: stalls immediately if pump blocks
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.pumpWebhooks(ctx, src)
	}()

	const total = 2000
	for i := 0; i < total; i++ {
		select {
		case src <- events.Event{Type: "download.grabbed", Data: map[string]any{"n": i}}:
		case <-time.After(250 * time.Millisecond):
			t.Fatalf("pump stalled at event %d while sink was blocked", i)
		}
	}

	// Wait until all 2000 have been processed by the pump loop (either queued or dropped).
	waitUntil(t, 2*time.Second, func() bool {
		e.mu.RLock()
		q := e.whq
		e.mu.RUnlock()
		return q != nil && q.enqueued.Load()+q.dropped.Load() == total
	}, "enqueued+dropped == 2000")

	e.mu.RLock()
	q := e.whq
	e.mu.RUnlock()
	enq := q.enqueued.Load()
	drp := q.dropped.Load()
	if enq+drp != total {
		t.Fatalf("enqueued(%d) + dropped(%d) != %d", enq, drp, total)
	}
	if enq < webhookQueueCap || enq > webhookQueueCap+webhookWorkers {
		t.Fatalf("expected enqueued in [%d, %d], got %d", webhookQueueCap, webhookQueueCap+webhookWorkers, enq)
	}
	snap := e.Snapshot()
	if snap.WebhooksDropped != drp {
		t.Fatalf("snapshot dropped=%d want %d", snap.WebhooksDropped, drp)
	}

	close(sink.gate)
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("pumpWebhooks did not exit after cancel")
	}
}

func TestWebhookQueueSlowSinkDeliversAll(t *testing.T) {
	sink := &slowCountSink{delay: 15 * time.Millisecond}
	e := &Engine{}
	e.SetWebhookSink(sink)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	src := make(chan events.Event)
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.pumpWebhooks(ctx, src)
	}()

	const count = 60
	for i := 0; i < count; i++ {
		src <- events.Event{Type: "download.grabbed", Data: map[string]any{"i": i}}
	}

	waitUntil(t, 5*time.Second, func() bool {
		return e.Snapshot().WebhooksSent == count
	}, "all 60 events dispatched")

	snap := e.Snapshot()
	if snap.WebhooksDropped != 0 || snap.WebhooksSent != count {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}
	cancel()
	<-done
}

func TestWebhookPumpFiltersNonDispatchable(t *testing.T) {
	sink := &slowCountSink{}
	e := &Engine{}
	e.SetWebhookSink(sink)

	ctx, cancel := context.WithCancel(context.Background())
	src := make(chan events.Event, 8)
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.pumpWebhooks(ctx, src)
	}()

	src <- events.Event{Type: "media.transcode_progress", Data: map[string]any{"pct": 50}}
	src <- events.Event{Type: "settings.updated", Data: map[string]any{"secret": "nope"}}
	src <- events.Event{Type: "download.grabbed", Data: map[string]any{"title": "Dune"}}

	waitUntil(t, 2*time.Second, func() bool {
		return sink.count.Load() == 1
	}, "1 dispatchable event delivered")
	time.Sleep(30 * time.Millisecond)
	if sink.count.Load() != 1 {
		t.Fatalf("expected exactly 1 dispatched event, got %d", sink.count.Load())
	}
	cancel()
	<-done
}

func TestWebhookPumpShutdownNoLeak(t *testing.T) {
	runtime.GC()
	base := runtime.NumGoroutine()

	sink := &blockingSink{gate: make(chan struct{})}
	e := &Engine{}
	e.SetWebhookSink(sink)

	ctx, cancel := context.WithCancel(context.Background())
	src := make(chan events.Event)
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.pumpWebhooks(ctx, src)
	}()

	for i := 0; i < 300; i++ {
		src <- events.Event{Type: "download.grabbed", Data: map[string]any{"i": i}}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("pumpWebhooks did not return within 1s")
	}

	waitUntil(t, 2*time.Second, func() bool {
		return runtime.NumGoroutine() <= base+2
	}, "goroutine count returns to baseline")
}

func TestWebhookPumpClonesData(t *testing.T) {
	sink := &slowCountSink{delay: 20 * time.Millisecond}
	e := &Engine{}
	e.SetWebhookSink(sink)

	ctx, cancel := context.WithCancel(context.Background())
	src := make(chan events.Event)
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.pumpWebhooks(ctx, src)
	}()

	payload := map[string]any{"title": "Original"}
	src <- events.Event{Type: "download.grabbed", Data: payload}
	// Mutate immediately after sending on unbuffered channel (pump already cloned before returning to loop).
	// Wait a hair to ensure pump executed maps.Clone before we mutate, wait: on unbuffered channel,
	// send completes BEFORE pump runs maps.Clone! So let's send a second event as a barrier to avoid
	// racing with the sender itself, then verify cloned map is independent!
	src <- events.Event{Type: "movie.added", Data: map[string]any{"title": "Barrier"}}
	payload["title"] = "MutatedAfterClone"

	waitUntil(t, 2*time.Second, func() bool {
		return sink.count.Load() == 2
	}, "2 events delivered")

	sink.mu.Lock()
	var got string
	for _, j := range sink.seen {
		if j.typ == "download.grabbed" {
			got, _ = j.data["title"].(string)
		}
	}
	sink.mu.Unlock()
	if got != "Original" {
		t.Fatalf("expected cloned value Original, got %q", got)
	}
	cancel()
	<-done
}

func TestWebhookDropWarnRateLimited(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	defer slog.SetDefault(prev)

	q := newWebhookQueue(&blockingSink{gate: make(chan struct{})}, 2)
	// Fill queue
	q.offer(webhookJob{typ: "download.grabbed"})
	q.offer(webhookJob{typ: "download.grabbed"})
	// Trigger 1000 drops rapidly
	for i := 0; i < 1000; i++ {
		q.offer(webhookJob{typ: "download.grabbed"})
	}
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 1 || !strings.Contains(lines[0], "dropped_total=") {
		t.Fatalf("expected exactly 1 rate-limited warn line with dropped_total, got %d lines: %q", len(lines), buf.String())
	}
}

func TestBridgeEndToEndWithRealBusAndStatusJSON(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	bus := events.NewBus(dbm)
	sink := &blockingSink{gate: make(chan struct{})}
	eng := NewEngine(dbm, nil, bus, nil, nil, nil, dir)
	eng.SetWebhookSink(sink)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		eng.runWebhookBridge(ctx)
	}()

	// Wait for bridge subscription and queue setup.
	waitUntil(t, 2*time.Second, func() bool {
		eng.mu.RLock()
		q := eng.whq
		eng.mu.RUnlock()
		return q != nil
	}, "webhook queue initialized")

	for i := 0; i < 400; i++ {
		bus.PublishEphemeral("download.grabbed", map[string]any{"n": i}, "movie", "1")
		if i%32 == 31 {
			time.Sleep(2 * time.Millisecond)
		}
	}

	waitUntil(t, 2*time.Second, func() bool {
		eng.mu.RLock()
		q := eng.whq
		eng.mu.RUnlock()
		return q.enqueued.Load() >= webhookQueueCap
	}, "queue filled from real bus")

	snap := eng.Snapshot()
	raw, _ := json.Marshal(snap)
	if !strings.Contains(string(raw), `"webhooks_dropped"`) || !strings.Contains(string(raw), `"webhook_queue_depth"`) {
		t.Fatalf("expected status JSON to expose webhooks_dropped and webhook_queue_depth, got %s", string(raw))
	}

	close(sink.gate)
	cancel()
	<-done
}
