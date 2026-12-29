package worker

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
)

type recordingWebhookSink struct {
	mu   sync.Mutex
	seen map[int]int
}

func (s *recordingWebhookSink) DispatchEvent(_ context.Context, _ string, data map[string]any) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seen == nil {
		s.seen = map[int]int{}
	}
	if v, ok := data["seq"]; ok {
		switch n := v.(type) {
		case int:
			s.seen[n]++
		case float64:
			s.seen[int(n)]++
		}
	}
	return 1
}

func (s *recordingWebhookSink) countSeq(n int) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.seen[n]
}

func (s *recordingWebhookSink) totalUnique() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.seen)
}

func TestPumpWebhooksReturnsWhenSourceClosedWithoutCancel(t *testing.T) {
	sink := &recordingWebhookSink{}
	e := &Engine{}
	e.SetWebhookSink(sink)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	src := make(chan events.Event, 4)
	src <- events.Event{ID: 1, Type: "download.grabbed", Data: map[string]any{"seq": 1}}
	close(src)

	done := make(chan struct{})
	go func() {
		defer close(done)
		e.pumpWebhooks(ctx, src)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("pumpWebhooks hung after source channel closed without context cancellation")
	}
	if sink.countSeq(1) != 1 {
		t.Fatalf("expected seq=1 delivered once, got %d", sink.countSeq(1))
	}
}

func TestWebhookBridgeSurvivesBusOverflowAndReplaysMissedEvents(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	bus := events.NewBus(dbm)
	// Seed a historical event before the bridge starts; overflow replay must not resend pre-startup events.
	if _, err := bus.Publish(context.Background(), "download.grabbed", map[string]any{"seq": -1}, "movie", "old"); err != nil {
		t.Fatalf("seed publish: %v", err)
	}

	sink := &recordingWebhookSink{}
	eng := NewEngine(dbm, nil, bus, nil, nil, nil, dir)
	eng.SetWebhookSink(sink)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		eng.runWebhookBridge(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()

	waitUntil(t, 2*time.Second, func() bool {
		eng.mu.RLock()
		q := eng.whq
		eng.mu.RUnlock()
		return q != nil
	}, "webhook bridge ready")

	// Publish a burst larger than the bus subscriber buffer (128) to force channel overflow/close
	// or verify every event in and after the burst is delivered without stalling the bridge.
	const burst = 160
	for i := 1; i <= burst; i++ {
		if _, err := bus.Publish(ctx, "download.grabbed", map[string]any{"seq": i}, "movie", "1"); err != nil {
			t.Fatalf("publish %d: %v", i, err)
		}
	}

	// Publish a post-burst sentinel event after the resubscribe backoff window.
	time.Sleep(200 * time.Millisecond)
	const sentinel = 9999
	if _, err := bus.Publish(ctx, "movie.added", map[string]any{"seq": sentinel}, "movie", "2"); err != nil {
		t.Fatalf("publish sentinel: %v", err)
	}

	waitUntil(t, 5*time.Second, func() bool {
		return sink.countSeq(sentinel) == 1 && sink.totalUnique() >= burst+1
	}, "sentinel and burst events delivered after overflow")

	if sink.countSeq(-1) != 0 {
		t.Fatalf("pre-startup historical event should not have been replayed, got %d deliveries", sink.countSeq(-1))
	}
}

func TestRunDiskSweepFailClosedUnderConcurrentBrake(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	eng := NewEngine(dbm, jobs.NewQueue(dbm), nil, nil, nil, nil, dir)

	probeStarted := make(chan struct{})
	releaseProbe := make(chan struct{})
	// Return a nonexistent media dir so diagnostics.CheckDiskFloor reports a volume error on media.
	eng.SetPathResolver(func(context.Context) (string, string) {
		close(probeStarted)
		<-releaseProbe
		return dir, filepath.Join(dir, "missing-nas-mount")
	})

	sweepDone := make(chan Status, 1)
	go func() {
		sweepDone <- eng.RunDiskSweep(context.Background())
	}()

	<-probeStarted
	// Simulate another sweep turning the low-disk brake ON while the first sweep is mid-probe.
	eng.mu.Lock()
	eng.status.LowDiskBrakeOn = true
	eng.mu.Unlock()
	close(releaseProbe)

	st := <-sweepDone
	if !st.LowDiskBrakeOn {
		t.Fatal("expected concurrent RunDiskSweep with a volume probe error to keep LowDiskBrakeOn=true")
	}
}

func TestReplaceOriginalSafelyRefusesClobberAndRestoresBackup(t *testing.T) {
	dir := t.TempDir()
	srcAbs := filepath.Join(dir, "Movie.mkv")
	tmpAbs := filepath.Join(dir, ".Movie.vibarr.tmp.1.mp4")
	finalAbs := filepath.Join(dir, "Movie.mp4")

	if err := os.WriteFile(srcAbs, []byte("original-mkv"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tmpAbs, []byte("converted-mp4"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(finalAbs, []byte("existing-mp4"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := replaceOriginalSafely(srcAbs, tmpAbs, finalAbs); err == nil {
		t.Fatal("expected replaceOriginalSafely to fail when destination extension file already exists")
	}
	gotSrc, err := os.ReadFile(srcAbs)
	if err != nil || string(gotSrc) != "original-mkv" {
		t.Fatalf("expected original source preserved, got %q err=%v", string(gotSrc), err)
	}
	gotFinal, err := os.ReadFile(finalAbs)
	if err != nil || string(gotFinal) != "existing-mp4" {
		t.Fatalf("expected existing destination untouched, got %q err=%v", string(gotFinal), err)
	}
}
