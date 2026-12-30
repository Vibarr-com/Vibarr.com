package worker

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestSafelyRecoversPanic(t *testing.T) {
	before := panicsRecovered.Load()
	ran := false
	safely("test", func() { ran = true; panic("bad record") })
	if !ran {
		t.Fatal("fn must run")
	}
	if got := panicsRecovered.Load() - before; got != 1 {
		t.Fatalf("expected 1 recovered panic, got %d", got)
	}
	safely("test", func() {}) // no panic: nothing recorded
	if got := panicsRecovered.Load() - before; got != 1 {
		t.Fatalf("clean run must not count as a panic, got %d", got)
	}
}

// panicOnceSink panics on the first webhook and succeeds afterwards.
type panicOnceSink struct{ calls atomic.Int64 }

func (p *panicOnceSink) DispatchEvent(context.Context, string, map[string]any) int {
	if p.calls.Add(1) == 1 {
		panic("malformed webhook target")
	}
	return 1
}

func TestWebhookWorkerSurvivesPanickingDispatch(t *testing.T) {
	sink := &panicOnceSink{}
	q := newWebhookQueue(sink, 8)
	ctx, cancel := context.WithCancel(context.Background())
	q.start(ctx, 1)
	q.offer(webhookJob{typ: "a"})
	q.offer(webhookJob{typ: "b"})
	deadline := time.Now().Add(3 * time.Second)
	for q.sent.Load() < 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	q.wait()
	if sink.calls.Load() != 2 || q.sent.Load() != 1 {
		t.Fatalf("worker must keep running after a panic: calls=%d sent=%d", sink.calls.Load(), q.sent.Load())
	}
}
