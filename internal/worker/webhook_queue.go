package worker

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
)

// WebhookSink abstracts *webhooks.Service for testing non-blocking buffered dispatch.
type WebhookSink interface {
	DispatchEvent(ctx context.Context, eventType string, data map[string]any) int
}

type webhookJob struct {
	typ  string
	data map[string]any
}

const (
	webhookQueueCap     = 256
	webhookWorkers      = 2 // x maxConcurrentHooks(4) inside DispatchEvent => <= 8 outbound POSTs
	webhookDropLogEvery = 10 * time.Second
)

type webhookQueue struct {
	ch       chan webhookJob
	sink     WebhookSink
	enqueued atomic.Int64
	dropped  atomic.Int64
	sent     atomic.Int64
	lastWarn atomic.Int64 // unix nanos, rate-limits saturation warnings
	wg       sync.WaitGroup
}

func newWebhookQueue(sink WebhookSink, capacity int) *webhookQueue {
	if capacity <= 0 {
		capacity = webhookQueueCap
	}
	return &webhookQueue{
		ch:   make(chan webhookJob, capacity),
		sink: sink,
	}
}

// offer enqueues a job without ever blocking. Returns false and emits a rate-limited warning if saturated.
func (q *webhookQueue) offer(j webhookJob) bool {
	select {
	case q.ch <- j:
		q.enqueued.Add(1)
		return true
	default:
		n := q.dropped.Add(1)
		now := time.Now().UnixNano()
		last := q.lastWarn.Load()
		if (last == 0 || now-last >= int64(webhookDropLogEvery)) && q.lastWarn.CompareAndSwap(last, now) {
			slog.Warn("webhook queue saturated; dropping event",
				"event", j.typ,
				"dropped_total", n,
				"cap", cap(q.ch),
			)
		}
		return false
	}
}

func (q *webhookQueue) start(ctx context.Context, workers int) {
	if workers <= 0 {
		workers = 1
	}
	for i := 0; i < workers; i++ {
		q.wg.Add(1)
		go func() {
			defer q.wg.Done()
			for {
				select {
				case <-ctx.Done():
					return
				case j, ok := <-q.ch:
					if !ok {
						return
					}
					safely("webhooks", func() {
						if n := q.sink.DispatchEvent(ctx, j.typ, j.data); n > 0 {
							q.sent.Add(int64(n))
						}
					})
				}
			}
		}()
	}
}

func (q *webhookQueue) wait() {
	q.wg.Wait()
}
