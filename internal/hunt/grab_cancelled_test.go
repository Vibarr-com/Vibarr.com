package hunt

import (
	"context"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/movies"
)

// A grab whose caller gives up (timeout, server stop) right after the release was handed to the
// downloader must still mark the slot grabbed, or the same title is searched and grabbed again.
func TestGrabMarksSlotGrabbedWhenCallerGivesUpAfterPush(t *testing.T) {
	fs := &fakeSearcher{
		results: []indexers.SearchResult{
			{IndexerID: 1, IndexerName: "Geek", Protocol: "newznab", Title: "Dune.2021.1080p.WEB-DL.HEVC-GRP", SizeGB: 5.0, Link: nzbLink("idx/1")},
		},
	}
	_, mov, _, dl, h := newTestEnv(t, fs)
	bg := context.Background()
	m, _ := mov.AddMovie(bg, movies.AddMovieInput{Title: "Dune", Year: 2021})
	out, err := h.SearchMovie(bg, m.ID, m.Slots[0].ID)
	if err != nil || len(out.Candidates) == 0 {
		t.Fatalf("SearchMovie: %v (%d candidates)", err, len(out.Candidates))
	}

	ctx, giveUp := context.WithCancel(bg)
	defer giveUp()
	// The clock is read once, between the push and the status update.
	h.now = func() time.Time {
		giveUp()
		return time.Now()
	}
	res, err := h.GrabMovie(ctx, m.ID, m.Slots[0].ID, out.Candidates[0].ID, false)
	if err != nil {
		t.Fatalf("GrabMovie: %v", err)
	}
	list, _ := dl.ListDownloads(bg, 10)
	if len(list) != 1 {
		t.Fatalf("expected the download to be recorded, got %d", len(list))
	}
	got, _ := mov.GetMovie(bg, m.ID)
	if got.Slots[0].Status != "grabbed" || res.TargetStatus != "grabbed" {
		t.Fatalf("slot must be grabbed once the download exists, got slot=%q result=%q", got.Slots[0].Status, res.TargetStatus)
	}
}
