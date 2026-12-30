package hunt

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestStoreTTLExpiry(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	st := NewStore(15*time.Minute, 500)
	st.SetClock(func() time.Time { return now })

	stored, _ := st.PutSet(TargetMovieSlot, 1, []Candidate{
		{TitleID: 1, SlotID: 1, ReleaseTitle: "Dune.2021.2160p.WEB-DL.mkv"},
	})
	if len(stored) != 1 {
		t.Fatalf("expected 1 stored candidate, got %d", len(stored))
	}
	if _, ok := st.Get(stored[0].ID); !ok {
		t.Fatal("expected candidate before TTL expiry")
	}

	now = now.Add(16 * time.Minute)
	if _, ok := st.Get(stored[0].ID); ok {
		t.Fatal("expected candidate to be expired after 16m")
	}
	if st.Len() != 0 {
		t.Fatalf("expected expired candidate lazily evicted, len=%d", st.Len())
	}
}

func TestStoreBoundedLRU(t *testing.T) {
	st := NewStore(15*time.Minute, 500)
	var firstID, lastID string
	for i := int64(1); i <= 600; i++ {
		stored, _ := st.PutSet(TargetMovieSlot, i, []Candidate{
			{TitleID: i, SlotID: i, ReleaseTitle: "Release"},
		})
		if i == 1 {
			firstID = stored[0].ID
		}
		if i == 600 {
			lastID = stored[0].ID
		}
	}
	if st.Len() != 500 {
		t.Fatalf("expected bounded len 500, got %d", st.Len())
	}
	if _, ok := st.Get(firstID); ok {
		t.Fatal("expected oldest entry to be LRU-evicted")
	}
	if _, ok := st.Get(lastID); !ok {
		t.Fatal("expected newest entry to remain")
	}
}

func TestPutSetReplacesTargetSet(t *testing.T) {
	st := NewStore(15*time.Minute, 500)
	first, _ := st.PutSet(TargetMovieSlot, 42, []Candidate{
		{TitleID: 10, SlotID: 42, ReleaseTitle: "Old.Release"},
	})
	second, _ := st.PutSet(TargetMovieSlot, 42, []Candidate{
		{TitleID: 10, SlotID: 42, ReleaseTitle: "New.Release"},
	})
	if _, ok := st.Get(first[0].ID); ok {
		t.Fatal("expected first set evicted on re-search")
	}
	if got, ok := st.Get(second[0].ID); !ok || got.ReleaseTitle != "New.Release" {
		t.Fatalf("expected new set retrievable, got ok=%v title=%q", ok, got.ReleaseTitle)
	}
	if st.Len() != 1 {
		t.Fatalf("expected len 1 after replacement, got %d", st.Len())
	}
}

func TestCandidateIDsUnguessable(t *testing.T) {
	hexRe := regexp.MustCompile(`^[0-9a-f]{32}$`)
	st := NewStore(15*time.Minute, 1500)
	seen := map[string]bool{}
	for i := int64(1); i <= 1000; i++ {
		stored, _ := st.PutSet(TargetEpisode, i, []Candidate{{TitleID: 1, EpisodeID: i, ReleaseTitle: "Ep"}})
		id := stored[0].ID
		if !hexRe.MatchString(id) {
			t.Fatalf("id %q does not match 32 hex chars", id)
		}
		if seen[id] {
			t.Fatalf("duplicate candidate id %q", id)
		}
		seen[id] = true
	}
}

func TestLinkNeverSerialized(t *testing.T) {
	c := Candidate{
		ID:           "abc",
		Kind:         TargetMovieSlot,
		TitleID:      1,
		SlotID:       2,
		ReleaseTitle: "Dune.2021.1080p.WEB-DL",
		Protocol:     "usenet",
		link:         "https://indexer.example/api?t=get&apikey=SUPER_SECRET_KEY_12345",
	}
	if c.Link() == "" {
		t.Fatal("expected Link() accessor to return internal URL")
	}
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	s := string(b)
	if strings.Contains(s, "SUPER_SECRET_KEY_12345") || strings.Contains(s, `"link"`) {
		t.Fatalf("link or secret leaked into JSON: %s", s)
	}
}

func TestTakeSingleUse(t *testing.T) {
	st := NewStore(15*time.Minute, 100)
	stored, _ := st.PutSet(TargetMovieSlot, 7, []Candidate{{TitleID: 1, SlotID: 7, ReleaseTitle: "Rel"}})
	if _, ok := st.Take(stored[0].ID); !ok {
		t.Fatal("first Take should succeed")
	}
	if _, ok := st.Take(stored[0].ID); ok {
		t.Fatal("second Take should fail")
	}
}
