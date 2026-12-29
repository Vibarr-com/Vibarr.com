package hunt

import (
	"container/list"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sync"
	"time"

	"github.com/vibarr/vibarr/internal/decision"
)

type TargetKind string

const (
	TargetMovieSlot TargetKind = "movie_slot"
	TargetEpisode   TargetKind = "episode"
)

// Candidate represents a single ranked indexer release cached server-side.
// link is intentionally unexported so indexer API keys never serialize to JSON or leave the process.
type Candidate struct {
	ID           string     `json:"candidate_id"`
	Kind         TargetKind `json:"kind"`
	TitleID      int64      `json:"title_id"`
	SlotID       int64      `json:"slot_id,omitempty"`
	EpisodeID    int64      `json:"episode_id,omitempty"`
	IndexerID    int64      `json:"indexer_id"`
	IndexerName  string     `json:"indexer_name"`
	ReleaseTitle string     `json:"release_title"`
	Protocol     string     `json:"protocol"` // normalized: usenet | torrent
	link         string
	SizeGB       float64                  `json:"size_gb"`
	Seeders      int                      `json:"seeders,omitempty"`
	SeedersKnown bool                     `json:"seeders_known,omitempty"`
	PublishDate  string                   `json:"publish_date"`
	Score        int                      `json:"score"`
	IsPack       bool                     `json:"is_pack,omitempty"`
	Accepted     bool                     `json:"accepted"`
	Blocklisted  bool                     `json:"blocklisted"`
	RejectReason string                   `json:"rejected_reason,omitempty"`
	Verdict      decision.DecisionVerdict `json:"verdict"`
	ProfileID    string                   `json:"profile_id"`
	expiresAt    time.Time
}

// Link returns the unexported indexer download URL for server-side hand-off.
func (c Candidate) Link() string {
	return c.link
}

type storeEntry struct {
	key       string
	targetKey string
	cand      Candidate
}

// Store is a bounded, concurrency-safe in-memory LRU + TTL candidate cache.
type Store struct {
	mu       sync.Mutex
	ttl      time.Duration
	max      int
	byID     map[string]*list.Element
	order    *list.List // front = most recent
	byTarget map[string][]string
	now      func() time.Time
}

func NewStore(ttl time.Duration, max int) *Store {
	if ttl <= 0 {
		ttl = 15 * time.Minute
	}
	if max <= 0 {
		max = 500
	}
	return &Store{
		ttl:      ttl,
		max:      max,
		byID:     map[string]*list.Element{},
		order:    list.New(),
		byTarget: map[string][]string{},
		now:      func() time.Time { return time.Now().UTC() },
	}
}

func (s *Store) SetClock(fn func() time.Time) {
	if fn == nil {
		return
	}
	s.mu.Lock()
	s.now = fn
	s.mu.Unlock()
}

func targetKey(kind TargetKind, targetID int64) string {
	return fmt.Sprintf("%s:%d", kind, targetID)
}

func newCandidateID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// Fallback to nanosecond entropy if crypto/rand ever fails
		return fmt.Sprintf("%032x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

// PutSet replaces any previous candidates for (kind, targetID), stores the new set with fresh
// unguessable IDs and TTL, and LRU-evicts oldest entries if total count exceeds max.
func (s *Store) PutSet(kind TargetKind, targetID int64, cands []Candidate) ([]Candidate, time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now()
	s.sweepExpiredLocked(now)

	tk := targetKey(kind, targetID)
	// Evict previous set for this target so repeated searches never bloat the store.
	if prevIDs, ok := s.byTarget[tk]; ok {
		for _, id := range prevIDs {
			if el, exists := s.byID[id]; exists {
				s.order.Remove(el)
				delete(s.byID, id)
			}
		}
		delete(s.byTarget, tk)
	}

	exp := now.Add(s.ttl)
	stored := make([]Candidate, len(cands))
	ids := make([]string, len(cands))

	// Push in reverse order so cands[0] (top-ranked) lands at the front (freshest) if capped.
	for i := len(cands) - 1; i >= 0; i-- {
		c := cands[i]
		c.ID = newCandidateID()
		c.Kind = kind
		c.expiresAt = exp
		ent := &storeEntry{
			key:       c.ID,
			targetKey: tk,
			cand:      c,
		}
		el := s.order.PushFront(ent)
		s.byID[c.ID] = el
		ids[i] = c.ID
		stored[i] = c
	}
	if len(ids) > 0 {
		s.byTarget[tk] = ids
	}

	for s.order.Len() > s.max {
		back := s.order.Back()
		if back == nil {
			break
		}
		s.removeElementLocked(back)
	}

	return stored, exp
}

// Get retrieves a non-expired candidate without consuming it.
func (s *Store) Get(id string) (Candidate, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	el, ok := s.byID[id]
	if !ok {
		return Candidate{}, false
	}
	ent := el.Value.(*storeEntry)
	if !ent.cand.expiresAt.After(s.now()) {
		s.removeElementLocked(el)
		return Candidate{}, false
	}
	s.order.MoveToFront(el)
	return ent.cand, true
}

// Take atomically retrieves and deletes a non-expired candidate (enforcing single-use grabs).
func (s *Store) Take(id string) (Candidate, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	el, ok := s.byID[id]
	if !ok {
		return Candidate{}, false
	}
	ent := el.Value.(*storeEntry)
	s.removeElementLocked(el)
	if !ent.cand.expiresAt.After(s.now()) {
		return Candidate{}, false
	}
	return ent.cand, true
}

// Purge clears all cached candidates (invoked on dev-reset and backup restore).
func (s *Store) Purge() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.byID = map[string]*list.Element{}
	s.order = list.New()
	s.byTarget = map[string][]string{}
}

// Len returns the number of currently stored entries.
func (s *Store) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.order.Len()
}

func (s *Store) sweepExpiredLocked(now time.Time) {
	for el := s.order.Back(); el != nil; {
		prev := el.Prev()
		ent := el.Value.(*storeEntry)
		if !ent.cand.expiresAt.After(now) {
			s.removeElementLocked(el)
		}
		el = prev
	}
}

func (s *Store) removeElementLocked(el *list.Element) {
	ent := el.Value.(*storeEntry)
	s.order.Remove(el)
	delete(s.byID, ent.key)
	if ids, ok := s.byTarget[ent.targetKey]; ok {
		kept := ids[:0]
		for _, id := range ids {
			if id != ent.key {
				kept = append(kept, id)
			}
		}
		if len(kept) == 0 {
			delete(s.byTarget, ent.targetKey)
		} else {
			s.byTarget[ent.targetKey] = kept
		}
	}
}
