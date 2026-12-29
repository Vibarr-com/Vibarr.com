package hunt

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/tv"
)

func TestRankRejectsDisallowedWorkspaceProtocolAndAutoHuntSkipReason(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	movSvc := movies.NewService(dbm)
	tvSvc := tv.NewService(dbm)
	dlSvc := downloads.NewService(dbm)
	dlSvc.SetProtocolPolicy(func(ctx context.Context, proto string) error {
		if proto == "torrent" {
			return errors.New("torrents are disabled in Workspace Mode")
		}
		return nil
	})

	m, err := movSvc.AddMovie(context.Background(), movies.AddMovieInput{
		TMDBID: 693134,
		Title:  "Dune: Part Two",
		Year:   2024,
	})
	if err != nil {
		t.Fatal(err)
	}

	searcher := &stubTMDBSearcher{
		tmdbResults: []indexers.SearchResult{
			{
				IndexerID: 1, IndexerName: "Torz", Protocol: "torrent",
				Title:  "Dune.Part.Two.2024.1080p.BluRay.x264-GRP",
				Link:   "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
				SizeGB: 7.5,
			},
			{
				IndexerID: 2, IndexerName: "Geek", Protocol: "usenet",
				Title:  "Dune.Part.Two.2024.1080p.WEB-DL.DDP5.1.H.264-GRP",
				Link:   nzbLink("example.invalid/nzb/1"),
				SizeGB: 5.2,
			},
		},
	}

	h := NewService(dbm, searcher, dlSvc, movSvc, tvSvc, nil)
	out, err := h.SearchMovie(context.Background(), m.ID, 0)
	if err != nil {
		t.Fatalf("SearchMovie error: %v", err)
	}
	if out.Accepted != 1 || out.Rejected != 1 {
		t.Fatalf("expected 1 accepted (usenet) and 1 rejected (torrent), got accepted=%d rejected=%d", out.Accepted, out.Rejected)
	}
	for _, c := range out.Candidates {
		if c.Protocol == "torrent" {
			if c.Accepted || !strings.Contains(c.RejectReason, "disabled in Workspace Mode") {
				t.Fatalf("expected torrent candidate rejected by workspace mode, got accepted=%v reason=%q", c.Accepted, c.RejectReason)
			}
		}
		if c.Protocol == "usenet" && !c.Accepted {
			t.Fatalf("expected usenet candidate accepted, got reason=%q", c.RejectReason)
		}
	}

	// Verify AutoHunt skip reason when both protocols are disabled (3rd-Party Apps Only).
	dlSvc.SetProtocolPolicy(func(ctx context.Context, proto string) error {
		return errors.New("native downloads disabled")
	})
	rep, err := h.AutoHunt(context.Background(), AutoHuntOptions{DryRun: false, MaxItems: 1})
	if err != nil {
		t.Fatalf("AutoHunt error: %v", err)
	}
	if !rep.Skipped || !strings.Contains(rep.SkipReason, "Workspace Mode") {
		t.Fatalf("expected Workspace Mode skip reason, got skipped=%v reason=%q", rep.Skipped, rep.SkipReason)
	}
}
