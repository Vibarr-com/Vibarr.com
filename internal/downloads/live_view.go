package downloads

import (
	"context"
	"sync"
	"time"
)

// LiveView is one combined read of every enabled built-in downloader, as the Activity page shows it.
type LiveView struct {
	Items       []LiveQueueItem
	Errors      []string
	Completed   []CompletedDownload
	SpeedLimits []ClientSpeedLimit
}

// A combined read is reused for liveViewActiveTTL while transfers are running, which is shorter
// than the Activity page's 3-second refresh, and for liveViewIdleTTL while nothing moves.
const (
	liveViewActiveTTL = 2 * time.Second
	liveViewIdleTTL   = 5 * time.Second
)

// liveViewPollTimeout bounds the shared poll, which runs detached from any single viewer.
const liveViewPollTimeout = 20 * time.Second

type liveViewCache struct {
	mu        sync.Mutex
	view      LiveView
	fetchedAt time.Time
	ttl       time.Duration
	gen       uint64
	inFlight  chan struct{}
}

// SharedLiveView returns the Activity page's combined read. Concurrent callers wait for one read
// instead of each starting their own, and a fresh enough result is reused. The returned slices are
// shared between callers and must not be modified.
func (s *Service) SharedLiveView(ctx context.Context) LiveView {
	c := &s.liveView
	for {
		c.mu.Lock()
		if !c.fetchedAt.IsZero() && time.Since(c.fetchedAt) < c.ttl {
			view := c.view
			c.mu.Unlock()
			return view
		}
		if wait := c.inFlight; wait != nil {
			c.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return LiveView{Errors: []string{ctx.Err().Error()}}
			}
		}
		done := make(chan struct{})
		c.inFlight = done
		gen := c.gen
		c.mu.Unlock()

		// Detached from the caller: a viewer that leaves must not abort the poll others wait on.
		pollCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), liveViewPollTimeout)
		view := s.pollLiveView(pollCtx)
		cancel()

		c.mu.Lock()
		if c.gen == gen {
			c.view, c.fetchedAt, c.ttl = view, time.Now(), liveViewTTL(view.Items)
		}
		c.inFlight = nil
		close(done)
		c.mu.Unlock()
		return view
	}
}

// liveViewTTL keeps the cached read short while anything is transferring and longer while idle.
func liveViewTTL(items []LiveQueueItem) time.Duration {
	for _, it := range items {
		if isLiveActive(it.State) || it.SpeedKBps > 0 || it.UploadKBps > 0 {
			return liveViewActiveTTL
		}
	}
	return liveViewIdleTTL
}

func (s *Service) pollLiveView(ctx context.Context) LiveView {
	var (
		view LiveView
		wg   sync.WaitGroup
	)
	wg.Add(3)
	go func() {
		defer wg.Done()
		if err := runSafe("poll_live_queues", "", func() {
			view.Items, view.Errors = s.PollLiveQueues(ctx)
		}); err != nil {
			view.Errors = append(view.Errors, err.Error())
		}
	}()
	go func() {
		defer wg.Done()
		_ = runSafe("poll_completed", "", func() {
			view.Completed, _ = s.PollCompleted(ctx)
		})
	}()
	go func() {
		defer wg.Done()
		_ = runSafe("poll_speed_limits", "", func() {
			view.SpeedLimits = s.PollClientSpeedLimits(ctx)
		})
	}()
	wg.Wait()
	return view
}

// invalidateLiveView drops the cached read so the next view reflects a change just made on a downloader.
// A poll already in flight may predate the change, so its result is not cached either.
func (s *Service) invalidateLiveView() {
	c := &s.liveView
	c.mu.Lock()
	c.fetchedAt = time.Time{}
	c.gen++
	c.mu.Unlock()
}
