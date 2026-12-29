package iptv

import (
	"context"
	"sync"
	"time"
)

// ViewerSlots limits how many household viewers can watch at the same time, because each one uses up
// one of the provider's allowed connections. A viewer holds a slot while a stream request of theirs is
// in flight and, for segmented playback (many short requests), for a short linger after the last one.
type ViewerSlots struct {
	// Linger is how long a viewer of a segmented stream keeps their slot between requests.
	Linger time.Duration
	// Now is the clock; overridable in tests.
	Now func() time.Time

	mu      sync.Mutex
	viewers map[string]*viewerSlot
	nextReq uint64
}

type viewerSlot struct {
	viewer  string
	channel string
	active  int
	until   time.Time
	started time.Time
	cancels map[uint64]context.CancelFunc
	gone    bool // taken over by the same viewer's newer channel
}

// NewViewerSlots returns a limiter with the default linger.
func NewViewerSlots() *ViewerSlots {
	return &ViewerSlots{Linger: 30 * time.Second, Now: time.Now, viewers: map[string]*viewerSlot{}}
}

func viewerSlotKey(viewer, channel string) string {
	return viewer + "\x00" + channel
}

// Acquire claims a slot for viewer when fewer than max streams are active.
func (v *ViewerSlots) Acquire(viewer string, max int) (release func(linger bool), ok bool) {
	return v.AcquireChannel(viewer, "", max)
}

// AcquireChannel claims a slot for (viewer, channel) against max concurrent streams.
// Reuses an active or lingering slot for the same (viewer, channel) so concurrent playlist and
// segment fetches for one channel share a slot, and switches a lingering (idle) slot of the same
// viewer when changing channels, while counting simultaneous different channels against max.
func (v *ViewerSlots) AcquireChannel(viewer, channel string, max int) (release func(linger bool), ok bool) {
	_, release, ok = v.acquire(context.Background(), viewer, channel, max, false)
	return release, ok
}

// ClaimChannel works like AcquireChannel, but when every slot is taken and one of them is this viewer
// watching another channel, that older stream is stopped (its context is cancelled) and the slot moves
// to the new channel, so changing channel never needs a free extra connection. The returned context
// must be used for the stream.
func (v *ViewerSlots) ClaimChannel(ctx context.Context, viewer, channel string, max int) (context.Context, func(linger bool), bool) {
	return v.acquire(ctx, viewer, channel, max, true)
}

func (v *ViewerSlots) acquire(parent context.Context, viewer, channel string, max int, takeOver bool) (context.Context, func(linger bool), bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	now := v.Now()
	for k, slot := range v.viewers {
		if slot.active == 0 && !now.Before(slot.until) {
			delete(v.viewers, k)
		}
	}
	key := viewerSlotKey(viewer, channel)
	slot := v.viewers[key]
	if slot == nil {
		// Reuse a lingering (idle) slot belonging to this viewer so channel zapping works cleanly.
		for oldKey, existing := range v.viewers {
			if existing.viewer == viewer && existing.active == 0 {
				delete(v.viewers, oldKey)
				existing.channel = channel
				existing.until = time.Time{}
				v.viewers[key] = existing
				slot = existing
				break
			}
		}
	}
	if slot == nil && takeOver && max > 0 && len(v.viewers) >= max {
		var oldKey string
		var oldest *viewerSlot
		for k, existing := range v.viewers {
			if existing.viewer == viewer && (oldest == nil || existing.started.Before(oldest.started)) {
				oldKey, oldest = k, existing
			}
		}
		if oldest != nil {
			delete(v.viewers, oldKey)
			oldest.gone = true
			for _, cancel := range oldest.cancels {
				cancel()
			}
		}
	}
	if slot == nil {
		if len(v.viewers) >= max {
			return nil, nil, false
		}
		slot = &viewerSlot{viewer: viewer, channel: channel, started: now}
		v.viewers[key] = slot
	}
	slot.active++
	ctx, cancel := context.WithCancel(parent)
	v.nextReq++
	reqID := v.nextReq
	if slot.cancels == nil {
		slot.cancels = map[uint64]context.CancelFunc{}
	}
	slot.cancels[reqID] = cancel
	var once sync.Once
	return ctx, func(linger bool) {
		once.Do(func() {
			v.mu.Lock()
			defer v.mu.Unlock()
			cancel()
			delete(slot.cancels, reqID)
			slot.active--
			if slot.active > 0 || slot.gone {
				return
			}
			curKey := viewerSlotKey(slot.viewer, slot.channel)
			if linger {
				slot.until = v.Now().Add(v.Linger)
			} else if v.viewers[curKey] == slot {
				delete(v.viewers, curKey)
			}
		})
	}, true
}

// InUse reports how many viewers currently hold a slot.
func (v *ViewerSlots) InUse() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	now := v.Now()
	n := 0
	for _, slot := range v.viewers {
		if slot.active > 0 || now.Before(slot.until) {
			n++
		}
	}
	return n
}

// WouldAdmit reports whether ClaimChannel would let viewer start channel now, without claiming anything.
func (v *ViewerSlots) WouldAdmit(viewer, channel string, max int) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	if max <= 0 {
		return false
	}
	now := v.Now()
	if _, ok := v.viewers[viewerSlotKey(viewer, channel)]; ok {
		return true
	}
	inUse := 0
	for _, slot := range v.viewers {
		if slot.active == 0 && !now.Before(slot.until) {
			continue
		}
		if slot.viewer == viewer {
			return true
		}
		inUse++
	}
	return inUse < max
}
