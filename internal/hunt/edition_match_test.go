package hunt

import (
	"context"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/movies"
)

func TestSearchMovieEnforcesSlotEdition(t *testing.T) {
	fs := &fakeSearcher{
		results: []indexers.SearchResult{
			{
				IndexerID:   1,
				IndexerName: "Geek",
				Protocol:    "newznab",
				Title:       "Blade.Runner.1982.1080p.BluRay.x264-GRP",
				SizeGB:      8.0,
				Link:        nzbLink("idx/standard"),
			},
			{
				IndexerID:   1,
				IndexerName: "Geek",
				Protocol:    "newznab",
				Title:       "Blade.Runner.1982.Final.Cut.1080p.BluRay.x264-GRP",
				SizeGB:      8.2,
				Link:        nzbLink("idx/finalcut"),
			},
		},
	}
	_, movSvc, _, _, h := newTestEnv(t, fs)
	ctx := context.Background()

	mov, err := movSvc.AddMovie(ctx, movies.AddMovieInput{
		Title: "Blade Runner",
		Year:  1982,
		Slots: []movies.SlotInput{
			{Label: "1080p Final Cut", Profile: "1080p-direct", Edition: "Final Cut"},
			{Label: "1080p Standard", Profile: "1080p-direct", Edition: "Standard"},
		},
	})
	if err != nil {
		t.Fatalf("AddMovie: %v", err)
	}

	finalCutOut, err := h.SearchMovie(ctx, mov.ID, mov.Slots[0].ID)
	if err != nil {
		t.Fatalf("SearchMovie(Final Cut): %v", err)
	}
	if finalCutOut.Accepted != 1 {
		t.Fatalf("Final Cut slot accepted = %d, want 1 (candidates=%+v)", finalCutOut.Accepted, finalCutOut.Candidates)
	}
	for _, c := range finalCutOut.Candidates {
		if strings.Contains(c.ReleaseTitle, "Final.Cut") {
			if !c.Accepted {
				t.Fatalf("expected Final Cut release to be accepted, rejected=%q", c.RejectReason)
			}
		} else {
			if c.Accepted {
				t.Fatalf("expected non-Final-Cut release %q to be rejected for Final Cut slot", c.ReleaseTitle)
			}
			if !strings.Contains(strings.ToLower(c.RejectReason), "edition") {
				t.Fatalf("expected reject reason to mention edition, got %q", c.RejectReason)
			}
		}
	}

	stdOut, err := h.SearchMovie(ctx, mov.ID, mov.Slots[1].ID)
	if err != nil {
		t.Fatalf("SearchMovie(Standard): %v", err)
	}
	if stdOut.Accepted != 2 {
		t.Fatalf("Standard slot accepted = %d, want 2", stdOut.Accepted)
	}
}
