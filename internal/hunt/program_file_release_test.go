package hunt

import (
	"context"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/movies"
)

// A release whose name ends in a program or script extension is a fake: it is shown as rejected with a
// plain reason, and the automatic hunt picks the real release instead of the higher-scored fake.
func TestReleaseNamedLikeProgramIsRejectedWithReason(t *testing.T) {
	fs := &fakeSearcher{
		results: []indexers.SearchResult{
			{IndexerID: 1, IndexerName: "Idx", Protocol: "newznab", Title: "Dune.2021.1080p.WEB-DL.DDP5.1.H.264-GRP.exe", SizeGB: 4, Link: nzbLink("idx/fake")},
			{IndexerID: 1, IndexerName: "Idx", Protocol: "newznab", Title: "Dune.2021.1080p.BluRay.x264-GRP.scr", SizeGB: 4, Link: nzbLink("idx/fake2")},
			{IndexerID: 1, IndexerName: "Idx", Protocol: "newznab", Title: "Dune.2021.720p.HDTV.x264-REAL", SizeGB: 2, Link: nzbLink("idx/real")},
		},
	}
	dbm, mov, _, dl, h := newTestEnv(t, fs)
	ctx := context.Background()
	m, err := mov.AddMovie(ctx, movies.AddMovieInput{Title: "Dune", Year: 2021})
	if err != nil {
		t.Fatalf("AddMovie: %v", err)
	}

	out, err := h.SearchMovie(ctx, m.ID, m.Slots[0].ID)
	if err != nil {
		t.Fatalf("SearchMovie: %v", err)
	}
	for _, c := range out.Candidates {
		isFake := strings.HasSuffix(c.ReleaseTitle, ".exe") || strings.HasSuffix(c.ReleaseTitle, ".scr")
		if isFake && c.Accepted {
			t.Fatalf("%s was accepted", c.ReleaseTitle)
		}
		if isFake && !strings.Contains(c.RejectReason, "program file") {
			t.Fatalf("%s rejected with %q, want a reason naming the program file", c.ReleaseTitle, c.RejectReason)
		}
	}
	if out.Candidates[0].ReleaseTitle != "Dune.2021.720p.HDTV.x264-REAL" {
		t.Fatalf("top candidate = %s, want the real release", out.Candidates[0].ReleaseTitle)
	}

	addHeldProvider(t, dl, "Provider")
	rep, err := h.AutoHunt(ctx, AutoHuntOptions{MaxItems: 1})
	if err != nil {
		t.Fatalf("AutoHunt: %v", err)
	}
	if rep.Grabbed != 1 || rep.Items[0].Release != "Dune.2021.720p.HDTV.x264-REAL" {
		t.Fatalf("auto hunt report %+v, want the real release grabbed", rep)
	}
	var blocked int
	if err := dbm.Main.QueryRow("SELECT COUNT(*) FROM downloads WHERE state = 'blocked'").Scan(&blocked); err != nil {
		t.Fatal(err)
	}
	if blocked != 0 {
		t.Fatalf("%d blocked download rows written for fake releases", blocked)
	}
}
