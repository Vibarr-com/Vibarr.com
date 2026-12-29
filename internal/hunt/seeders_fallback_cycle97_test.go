package hunt

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/movies"
)

func TestRankRejectsZeroSeederDeadTorrentsAndPrefersHigherSeeders(t *testing.T) {
	fs := &fakeSearcher{
		results: []indexers.SearchResult{
			{IndexerID: 1, IndexerName: "IdxA", Protocol: "torznab", Title: "Dune.2021.1080p.WEB-DL.H265-DEAD", SizeGB: 4.0, Seeders: 0, SeedersKnown: true, Link: "magnet:?xt=urn:btih:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
			{IndexerID: 2, IndexerName: "IdxB", Protocol: "torznab", Title: "Dune.2021.1080p.WEB-DL.H265-LOW", SizeGB: 4.0, Seeders: 2, SeedersKnown: true, Link: "magnet:?xt=urn:btih:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"},
			{IndexerID: 3, IndexerName: "IdxC", Protocol: "torznab", Title: "Dune.2021.1080p.WEB-DL.H265-HEALTHY", SizeGB: 5.5, Seeders: 150, SeedersKnown: true, Link: "magnet:?xt=urn:btih:cccccccccccccccccccccccccccccccccccccccc"},
			{IndexerID: 4, IndexerName: "IdxD", Protocol: "torznab", Title: "Dune.2021.1080p.WEB-DL.H265-UNKNOWN", SizeGB: 4.2, Seeders: 0, SeedersKnown: false, Link: "magnet:?xt=urn:btih:dddddddddddddddddddddddddddddddddddddddd"},
		},
	}
	_, mov, _, _, h := newTestEnv(t, fs)
	ctx := context.Background()

	m, err := mov.AddMovie(ctx, movies.AddMovieInput{
		Title: "Dune",
		Year:  2021,
		Slots: []movies.SlotInput{{Label: "1080p", Profile: "1080p-direct"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := h.SearchMovie(ctx, m.ID, m.Slots[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if out.Accepted != 3 || out.Rejected != 1 {
		t.Fatalf("expected 3 accepted + 1 dead-torrent rejected, got accepted=%d rejected=%d", out.Accepted, out.Rejected)
	}
	if out.Candidates[0].ReleaseTitle != "Dune.2021.1080p.WEB-DL.H265-HEALTHY" {
		t.Fatalf("expected 150-seeder release ranked #1 over equal-score 2-seeder release, got %q", out.Candidates[0].ReleaseTitle)
	}
	dead := out.Candidates[len(out.Candidates)-1]
	if dead.Accepted || !strings.Contains(strings.ToLower(dead.RejectReason), "0 seeders") {
		t.Fatalf("dead torrent should be rejected with 0-seeders reason, got %+v", dead)
	}
}

func TestAutoHuntFallsBackToNextCandidateWhenTopNZBIsDead404(t *testing.T) {
	idxSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "dead404") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/x-nzb")
		_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><nzb xmlns="http://www.newzbin.com/DTD/2003/nzb"><file subject="ok"><segments><segment bytes="10" number="1">id@host</segment></segments></file></nzb>`)
	}))
	defer idxSrv.Close()

	fs := &fakeSearcher{
		results: []indexers.SearchResult{
			// Higher score (HEVC + 1080p + WEB-DL + PROPER) but dead 404 link on indexer
			{IndexerID: 1, IndexerName: "IdxA", Protocol: "newznab", Title: "Arrival.2016.1080p.WEB-DL.PROPER.H265.HEVC-DEAD", SizeGB: 4.5, Link: idxSrv.URL + "/dead404.nzb"},
			// Slightly lower score (no PROPER) but healthy NZB
			{IndexerID: 2, IndexerName: "IdxB", Protocol: "newznab", Title: "Arrival.2016.1080p.WEB-DL.H265.HEVC-GOOD", SizeGB: 4.5, Link: idxSrv.URL + "/good.nzb"},
		},
	}

	_, mov, _, dl, h := newTestEnv(t, fs)
	ctx := context.Background()
	addHeldProvider(t, dl, "Provider")
	if _, err := mov.AddMovie(ctx, movies.AddMovieInput{
		Title: "Arrival",
		Year:  2016,
		Slots: []movies.SlotInput{{Label: "1080p", Profile: "1080p-direct"}},
	}); err != nil {
		t.Fatal(err)
	}

	rep, err := h.AutoHunt(ctx, AutoHuntOptions{DryRun: false, MaxItems: 3})
	if err != nil {
		t.Fatalf("AutoHunt error: %v", err)
	}
	if rep.Grabbed != 1 || rep.Failed != 0 {
		t.Fatalf("expected immediate fallback grab (Grabbed=1, Failed=0), got %+v", rep)
	}
	if len(rep.Items) != 1 || rep.Items[0].Release != "Arrival.2016.1080p.WEB-DL.H265.HEVC-GOOD" {
		t.Fatalf("expected fallback GOOD release grabbed, got %+v", rep.Items)
	}
}
