package downloads

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"sync"
	"time"
)

// availability says how ready a client is to take a new download.
type availability int

const (
	// availReady: nothing known against it.
	availReady availability = iota
	// availBusy: it would accept the download but would not start it now (paused by the owner, disk
	// nearly full, or already at its limit of downloads at once). Used only when no ready client
	// exists, so a single-client install keeps queueing downloads exactly as before.
	availBusy
	// availCooling: it failed moments ago. Tried only after every other client.
	availCooling
	// availBlocked: it must not get this download (size outside the limits the owner set for it).
	availBlocked
)

func (a availability) String() string {
	switch a {
	case availReady:
		return "ready"
	case availBusy:
		return "busy"
	case availCooling:
		return "cooling"
	default:
		return "blocked"
	}
}

type clientState struct {
	Client clientCreds
	Avail  availability
	Code   string
	Detail string
}

// clientCoolOff is how long a client that just failed is tried last instead of first.
const clientCoolOff = 60 * time.Second

// clientHealth remembers, in memory only, which clients failed recently.
type clientHealth struct {
	mu        sync.Mutex
	downUntil map[int64]time.Time
	downWhy   map[int64]string
}

func (h *clientHealth) markDown(id int64, until time.Time, why string) (wasUp bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.downUntil == nil {
		h.downUntil = map[int64]time.Time{}
		h.downWhy = map[int64]string{}
	}
	_, known := h.downUntil[id]
	h.downUntil[id] = until
	h.downWhy[id] = why
	return !known
}

func (h *clientHealth) markUp(id int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.downUntil, id)
	delete(h.downWhy, id)
}

func (h *clientHealth) cooling(id int64, now time.Time) (bool, string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	until, ok := h.downUntil[id]
	if !ok || !now.Before(until) {
		return false, ""
	}
	return true, h.downWhy[id]
}

// noteClientFailure records that a client could not be used just now, so the next downloads go
// to the others first.
func (s *Service) noteClientFailure(c clientCreds, err error) {
	if err == nil {
		return
	}
	s.health.markDown(c.ID, s.nowUTC().Add(clientCoolOff), shortFailure(c, err))
}

// shortFailure words a client failure for the routing preview without the client's address.
func shortFailure(c clientCreds, err error) string {
	if isUnreachableError(err) {
		return "it could not be reached"
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) && urlErr.Err != nil {
		err = urlErr.Err
	}
	return RedactError(err, c.Secret)
}

// clientStates works out how ready each client is for a download of sizeBytes (0 = size unknown).
func (s *Service) clientStates(ctx context.Context, clients []clientCreds, sizeBytes int64) []clientState {
	out := make([]clientState, len(clients))
	var wg sync.WaitGroup
	for i, c := range clients {
		wg.Add(1)
		go func(i int, c clientCreds) {
			defer wg.Done()
			if err := runSafe("client_state", c.Name, func() {
				out[i] = s.clientStateOf(ctx, c, sizeBytes)
			}); err != nil {
				out[i] = clientState{Client: c, Avail: availBlocked, Code: "error", Detail: err.Error()}
			}
		}(i, c)
	}
	wg.Wait()
	return out
}

func (s *Service) clientStateOf(ctx context.Context, c clientCreds, sizeBytes int64) clientState {
	st := clientState{Client: c}
	gb := int64(1) << 30
	if sizeBytes > 0 && c.Routing.MaxSizeGB > 0 && sizeBytes > int64(c.Routing.MaxSizeGB)*gb {
		st.Avail, st.Code = availBlocked, "too_large"
		st.Detail = fmt.Sprintf("the download is larger than this client's %d GB limit", c.Routing.MaxSizeGB)
		return st
	}
	if sizeBytes > 0 && c.Routing.MinSizeGB > 0 && sizeBytes < int64(c.Routing.MinSizeGB)*gb {
		st.Avail, st.Code = availBlocked, "too_small"
		st.Detail = fmt.Sprintf("the download is smaller than this client's %d GB minimum", c.Routing.MinSizeGB)
		return st
	}
	now := s.nowUTC()
	if down, why := s.health.cooling(c.ID, now); down {
		st.Avail, st.Code, st.Detail = availCooling, "unreachable", "it failed a moment ago: "+why
		return st
	}

	paused := false
	if c.Kind == ClientKindVibarrUsenet && s.native != nil {
		if blocked, reason := s.native.checkDiskBrake(ctx, s.native.resolveStagingDir(ctx), "download"); blocked {
			// Built-in Usenet queues safely in a paused-for-disk state (0 bytes fetched) and auto-resumes
			// once space returns, while routing still prefers any other healthy client first.
			st.Avail, st.Code, st.Detail = availBusy, "disk_full", reason
			return st
		}
		s.native.mu.Lock()
		paused = s.native.globalPaused
		s.native.mu.Unlock()
	}
	if paused {
		st.Avail, st.Code, st.Detail = availBusy, "paused", "it is paused"
		return st
	}
	if c.Routing.MaxActive > 0 {
		var active int
		if err := s.db.ReadMain().QueryRowContext(ctx,
			"SELECT COUNT(*) FROM downloads WHERE client_id = ? AND state IN ('grabbed','downloading')", c.ID,
		).Scan(&active); err == nil && active >= c.Routing.MaxActive {
			st.Avail, st.Code = availBusy, "at_limit"
			st.Detail = fmt.Sprintf("it already has %d downloads (its limit is %d)", active, c.Routing.MaxActive)
			return st
		}
	}
	return st
}
