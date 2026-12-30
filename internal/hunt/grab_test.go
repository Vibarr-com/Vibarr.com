package hunt

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/tv"
)

type fakeTorrentGate struct {
	err error
}

func (g *fakeTorrentGate) CheckTorrent(_ context.Context, _, _ string) error {
	return g.err
}

func TestGrabMovieMarksSlotGrabbedAndRecordsSlotID(t *testing.T) {
	fs := &fakeSearcher{
		results: []indexers.SearchResult{
			{IndexerID: 1, IndexerName: "Geek", Protocol: "newznab", Title: "Dune.2021.1080p.WEB-DL.HEVC-GRP", SizeGB: 5.0, Link: nzbLink("idx/1")},
		},
	}
	_, mov, _, dl, h := newTestEnv(t, fs)
	ctx := context.Background()
	m, _ := mov.AddMovie(ctx, movies.AddMovieInput{Title: "Dune", Year: 2021})
	out, err := h.SearchMovie(ctx, m.ID, m.Slots[0].ID)
	if err != nil {
		t.Fatalf("SearchMovie: %v", err)
	}
	res, err := h.GrabMovie(ctx, m.ID, m.Slots[0].ID, out.Candidates[0].ID, false)
	if err != nil {
		t.Fatalf("GrabMovie: %v", err)
	}
	if res.Download.SlotID != m.Slots[0].ID || res.TargetStatus != "grabbed" {
		t.Fatalf("unexpected grab result: %+v", res)
	}
	got, _ := mov.GetMovie(ctx, m.ID)
	if got.Slots[0].Status != "grabbed" {
		t.Fatalf("expected slot status grabbed, got %q", got.Slots[0].Status)
	}
	list, _ := dl.ListDownloads(ctx, 10)
	if len(list) != 1 || list[0].SlotID != m.Slots[0].ID {
		t.Fatalf("expected download with slot_id=%d, got %+v", m.Slots[0].ID, list)
	}
}

func TestGrabEpisodeMarksEpisodeGrabbed(t *testing.T) {
	fs := &fakeSearcher{
		results: []indexers.SearchResult{
			{IndexerID: 1, IndexerName: "Geek", Protocol: "newznab", Title: "Severance.S01E01.1080p.WEB-DL.HEVC", SizeGB: 1.5, Link: nzbLink("idx/1")},
		},
	}
	_, _, tvSvc, dl, h := newTestEnv(t, fs)
	ctx := context.Background()
	sr, _ := tvSvc.AddSeries(ctx, tv.AddSeriesInput{Title: "Severance", Year: 2022, InitialSeasons: 1, EpsPerSeason: 2})
	ep := sr.Episodes[0]
	out, err := h.SearchEpisode(ctx, sr.ID, ep.ID, "1080p-direct")
	if err != nil {
		t.Fatalf("SearchEpisode: %v", err)
	}
	res, err := h.GrabEpisode(ctx, sr.ID, ep.ID, out.Candidates[0].ID, false)
	if err != nil {
		t.Fatalf("GrabEpisode: %v", err)
	}
	if res.Download.EpisodeID != ep.ID || res.TargetStatus != "grabbed" {
		t.Fatalf("unexpected grab result: %+v", res)
	}
	gotEp, _, _ := tvSvc.GetEpisode(ctx, sr.ID, ep.ID)
	if gotEp.Status != "grabbed" {
		t.Fatalf("expected episode status grabbed, got %q", gotEp.Status)
	}
	list, _ := dl.ListDownloads(ctx, 10)
	if len(list) != 1 || list[0].EpisodeID != ep.ID {
		t.Fatalf("expected download with episode_id=%d, got %+v", ep.ID, list)
	}
}

func TestGrabKillSwitchLeavesStateUntouchedAndUsenetBypasses(t *testing.T) {
	fs := &fakeSearcher{
		results: []indexers.SearchResult{
			{IndexerID: 1, IndexerName: "TorIdx", Protocol: "torznab", Title: "Dune.2021.1080p.WEB-DL.HEVC-TOR", SizeGB: 5.0, Link: torrentLink("idx/tor")},
			{IndexerID: 2, IndexerName: "NzbIdx", Protocol: "newznab", Title: "Dune.2021.1080p.WEB-DL.HEVC-NZB", SizeGB: 5.1, Link: nzbLink("idx/nzb")},
		},
	}
	_, mov, _, dl, h := newTestEnv(t, fs)
	dl.SetTorrentGate(&fakeTorrentGate{err: &downloads.GateError{Status: "down", Reason: "gluetun unreachable"}})

	ctx := context.Background()
	m, _ := mov.AddMovie(ctx, movies.AddMovieInput{Title: "Dune", Year: 2021})
	out, _ := h.SearchMovie(ctx, m.ID, m.Slots[0].ID)

	var torID, nzbID string
	for _, c := range out.Candidates {
		if c.Protocol == "torrent" {
			torID = c.ID
		} else {
			nzbID = c.ID
		}
	}

	_, err := h.GrabMovie(ctx, m.ID, m.Slots[0].ID, torID, false)
	var gateErr *downloads.GateError
	if !errors.As(err, &gateErr) {
		t.Fatalf("expected *downloads.GateError, got %v", err)
	}
	// Candidate must still be cached for retry, slot still missing, zero downloads created.
	if _, ok := h.Store().Get(torID); !ok {
		t.Fatal("candidate should remain in store after kill-switch block")
	}
	got, _ := mov.GetMovie(ctx, m.ID)
	if got.Slots[0].Status != "missing" {
		t.Fatalf("slot must remain missing, got %q", got.Slots[0].Status)
	}
	list, _ := dl.ListDownloads(ctx, 10)
	if len(list) != 0 {
		t.Fatalf("expected 0 downloads after kill-switch block, got %d", len(list))
	}

	// Usenet must bypass the torrent kill-switch cleanly.
	if _, err := h.GrabMovie(ctx, m.ID, m.Slots[0].ID, nzbID, false); err != nil {
		t.Fatalf("usenet grab should bypass torrent kill-switch: %v", err)
	}
}

func TestGrabRejectsCrossTargetCandidate(t *testing.T) {
	fs := &fakeSearcher{
		results: []indexers.SearchResult{
			{IndexerID: 1, IndexerName: "Geek", Protocol: "newznab", Title: "Dune.2021.1080p.WEB-DL.HEVC", SizeGB: 5.0, Link: nzbLink("idx.local/get?id=10")},
		},
	}
	_, mov, _, _, h := newTestEnv(t, fs)
	ctx := context.Background()
	m1, _ := mov.AddMovie(ctx, movies.AddMovieInput{
		Title: "Dune",
		Year:  2021,
		Slots: []movies.SlotInput{{Label: "1080p", Profile: "1080p-direct"}, {Label: "4K", Profile: "2160p-dv-remux"}},
	})
	m2, _ := mov.AddMovie(ctx, movies.AddMovieInput{Title: "Arrival", Year: 2016})

	out, _ := h.SearchMovie(ctx, m1.ID, m1.Slots[0].ID)
	cid := out.Candidates[0].ID

	if _, err := h.GrabMovie(ctx, m1.ID, m1.Slots[1].ID, cid, false); !errors.Is(err, ErrCandidateMismatch) {
		t.Fatalf("expected ErrCandidateMismatch for wrong slot, got %v", err)
	}
	if _, err := h.GrabMovie(ctx, m2.ID, m2.Slots[0].ID, cid, false); !errors.Is(err, ErrCandidateMismatch) {
		t.Fatalf("expected ErrCandidateMismatch for wrong movie, got %v", err)
	}
}

func TestGrabRechecksBlocklistAndForceRules(t *testing.T) {
	fs := &fakeSearcher{
		results: []indexers.SearchResult{
			{IndexerID: 1, IndexerName: "Geek", Protocol: "newznab", Title: "Dune.2021.1080p.WEB-DL.HEVC", SizeGB: 5.0, Link: nzbLink("idx.local/get?id=11")},
			{IndexerID: 1, IndexerName: "Geek", Protocol: "newznab", Title: "Dune.2021.CAM.x264", SizeGB: 1.0, Link: nzbLink("idx.local/get?id=12")},
		},
	}
	dbm, mov, _, _, h := newTestEnv(t, fs)
	ctx := context.Background()
	m, _ := mov.AddMovie(ctx, movies.AddMovieInput{Title: "Dune", Year: 2021})
	out, _ := h.SearchMovie(ctx, m.ID, m.Slots[0].ID)

	var goodID, camID string
	for _, c := range out.Candidates {
		if c.Accepted {
			goodID = c.ID
		} else {
			camID = c.ID
		}
	}

	// Blocklist the accepted release AFTER the search ran.
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			"INSERT INTO release_blocklist (release_title, indexer_name, media_type, reason, created_at) VALUES (?, 'Geek', 'movie', 'corrupt', ?)",
			"Dune.2021.1080p.WEB-DL.HEVC", time.Now().UTC().Format(time.RFC3339),
		)
		return err
	})
	if _, err := h.GrabMovie(ctx, m.ID, m.Slots[0].ID, goodID, true); !errors.Is(err, ErrCandidateBlocklisted) {
		t.Fatalf("expected ErrCandidateBlocklisted even with force=true, got %v", err)
	}

	// Rejected (non-blocklisted) candidate fails without force, succeeds with force=true.
	if _, err := h.GrabMovie(ctx, m.ID, m.Slots[0].ID, camID, false); !errors.Is(err, ErrCandidateRejected) {
		t.Fatalf("expected ErrCandidateRejected without force, got %v", err)
	}
	if _, err := h.GrabMovie(ctx, m.ID, m.Slots[0].ID, camID, true); err != nil {
		t.Fatalf("expected rejected candidate grab to succeed with force=true: %v", err)
	}
}

func TestGrabHygieneBlockedAndDoesNotDowngradeAvailable(t *testing.T) {
	fs := &fakeSearcher{
		results: []indexers.SearchResult{
			{IndexerID: 1, IndexerName: "Geek", Protocol: "newznab", Title: "Dune.2021.1080p.WEB-DL.HEVC.exe", SizeGB: 5.0, Link: nzbLink("idx.local/get?id=13")},
			{IndexerID: 1, IndexerName: "Geek", Protocol: "newznab", Title: "Dune.2021.1080p.WEB-DL.HEVC.mkv", SizeGB: 5.0, Link: nzbLink("idx.local/get?id=14")},
		},
	}
	dbm, mov, _, _, h := newTestEnv(t, fs)
	ctx := context.Background()
	m, _ := mov.AddMovie(ctx, movies.AddMovieInput{Title: "Dune", Year: 2021})
	out, _ := h.SearchMovie(ctx, m.ID, m.Slots[0].ID)

	var exeID, mkvID string
	for _, c := range out.Candidates {
		if c.ReleaseTitle == "Dune.2021.1080p.WEB-DL.HEVC.exe" {
			exeID = c.ID
		} else {
			mkvID = c.ID
		}
	}

	// Hygiene-blocked release returns state=blocked and keeps slot missing.
	res, err := h.GrabMovie(ctx, m.ID, m.Slots[0].ID, exeID, true)
	if err != nil {
		t.Fatalf("expected hygiene-blocked grab to return blocked download, got err=%v", err)
	}
	if res.Download.State != "blocked" || res.TargetStatus != "missing" {
		t.Fatalf("expected state=blocked & slot=missing, got state=%q slot=%q", res.Download.State, res.TargetStatus)
	}

	// Mark slot available, then re-grab upgrade -> must NOT downgrade status from available to grabbed.
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE slots SET status = 'available' WHERE id = ?", m.Slots[0].ID)
		return err
	})
	res2, err := h.GrabMovie(ctx, m.ID, m.Slots[0].ID, mkvID, false)
	if err != nil {
		t.Fatalf("GrabMovie upgrade: %v", err)
	}
	if res2.TargetStatus != "available" {
		t.Fatalf("expected available slot not downgraded, got %q", res2.TargetStatus)
	}
}
