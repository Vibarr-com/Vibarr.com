package hunt

import (
	"context"
	"math/rand"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/movies"
)

func searchOrder(t *testing.T, results []indexers.SearchResult) []string {
	t.Helper()
	_, mov, _, _, h := newTestEnv(t, &fakeSearcher{results: results})
	ctx := context.Background()
	m, err := mov.AddMovie(ctx, movies.AddMovieInput{Title: "Dune", Year: 2021, Slots: []movies.SlotInput{{Label: "1080p", Profile: "1080p-direct"}}})
	if err != nil {
		t.Fatalf("AddMovie: %v", err)
	}
	out, err := h.SearchMovie(ctx, m.ID, m.Slots[0].ID)
	if err != nil {
		t.Fatalf("SearchMovie: %v", err)
	}
	order := make([]string, 0, len(out.Candidates))
	for _, c := range out.Candidates {
		order = append(order, c.ReleaseTitle)
	}
	return order
}

// The candidate the auto-hunt grabs is the first one, so equally scored releases must come out in
// the same order however the indexers happened to answer.
func TestCandidateOrderIgnoresIndexerResponseOrder(t *testing.T) {
	pool := []indexers.SearchResult{
		{IndexerID: 1, IndexerName: "T1", Protocol: "torznab", Title: "Dune.2021.1080p.WEB-DL.x265-AAA", SizeGB: 3, Seeders: 10, SeedersKnown: true, Link: torrentLink("idx/a")},
		{IndexerID: 2, IndexerName: "U1", Protocol: "newznab", Title: "Dune.2021.1080p.WEB-DL.x265-BBB", SizeGB: 2, Link: nzbLink("idx/b")},
		{IndexerID: 1, IndexerName: "T1", Protocol: "torznab", Title: "Dune.2021.1080p.WEB-DL.x265-CCC", SizeGB: 1, Seeders: 5, SeedersKnown: true, Link: torrentLink("idx/c")},
		{IndexerID: 2, IndexerName: "U1", Protocol: "newznab", Title: "Dune.2021.1080p.WEB-DL.x265-DDD", SizeGB: 2, Link: nzbLink("idx/d")},
		{IndexerID: 3, IndexerName: "U2", Protocol: "newznab", Title: "Dune.2021.1080p.WEB-DL.x265-DDD", SizeGB: 2, Link: nzbLink("idx/e")},
		{IndexerID: 1, IndexerName: "T1", Protocol: "torznab", Title: "Dune.2021.1080p.WEB-DL.x265-EEE", SizeGB: 1, Seeders: 5, SeedersKnown: true, Link: torrentLink("idx/f")},
	}
	want := strings.Join(searchOrder(t, pool), "\n")
	rng := rand.New(rand.NewSource(3))
	for i := 0; i < 12; i++ {
		perm := append([]indexers.SearchResult{}, pool...)
		rng.Shuffle(len(perm), func(a, b int) { perm[a], perm[b] = perm[b], perm[a] })
		if got := strings.Join(searchOrder(t, perm), "\n"); got != want {
			t.Fatalf("candidate order depends on indexer response order:\n%s\n--- versus ---\n%s", got, want)
		}
	}
}

// candidateBefore must be a strict weak ordering or sorting can return any order at all.
func TestCandidateOrderingIsTransitive(t *testing.T) {
	rng := rand.New(rand.NewSource(11))
	gen := func() Candidate {
		c := Candidate{
			Accepted:     rng.Intn(4) > 0,
			Blocklisted:  rng.Intn(6) == 0,
			Score:        40 + 5*rng.Intn(3),
			IsPack:       rng.Intn(4) == 0,
			Protocol:     []string{"usenet", "torrent"}[rng.Intn(2)],
			SizeGB:       float64(1 + rng.Intn(3)),
			ReleaseTitle: []string{"A", "B"}[rng.Intn(2)],
			IndexerID:    int64(1 + rng.Intn(2)),
		}
		if c.Protocol == "torrent" {
			c.Seeders = 5 * rng.Intn(3)
		}
		return c
	}
	for i := 0; i < 20000; i++ {
		a, b, c := gen(), gen(), gen()
		if candidateBefore(a, a) {
			t.Fatalf("irreflexivity broken for %+v", a)
		}
		if candidateBefore(a, b) && candidateBefore(b, a) {
			t.Fatalf("asymmetry broken for %+v and %+v", a, b)
		}
		if candidateBefore(a, b) && candidateBefore(b, c) && !candidateBefore(a, c) {
			t.Fatalf("transitivity broken:\n a=%+v\n b=%+v\n c=%+v", a, b, c)
		}
		// Incomparability must be transitive too, otherwise equal elements are not an equivalence class.
		eq := func(x, y Candidate) bool { return !candidateBefore(x, y) && !candidateBefore(y, x) }
		if eq(a, b) && eq(b, c) && !eq(a, c) {
			t.Fatalf("equivalence is not transitive:\n a=%+v\n b=%+v\n c=%+v", a, b, c)
		}
	}
}
