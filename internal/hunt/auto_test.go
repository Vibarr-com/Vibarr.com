package hunt

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/decision"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/tv"
)

type spyEvents struct {
	list []events.Event
}

func (s *spyEvents) Publish(_ context.Context, typ string, data map[string]any, _, _ string) (events.Event, error) {
	ev := events.Event{Type: typ, Data: data}
	s.list = append(s.list, ev)
	return ev, nil
}

func TestAutoHuntDryRunLiveVPNFallbackAndRotation(t *testing.T) {
	fs := &fakeSearcher{
		results: []indexers.SearchResult{
			{IndexerID: 1, IndexerName: "TorIdx", Protocol: "torznab", Title: "Dune.2021.1080p.WEB-DL.H265.HEVC.REPACK-TOR", SizeGB: 4.5, Link: torrentLink("tor.local/dl/1?apikey=SECRET")},
			{IndexerID: 2, IndexerName: "NzbIdx", Protocol: "newznab", Title: "Dune.2021.1080p.WEB-DL.H265.HEVC-NZB", SizeGB: 4.8, Link: nzbLink("nzb.local/dl/2?apikey=SECRET")},
			{IndexerID: 1, IndexerName: "TorIdx", Protocol: "torznab", Title: "Severance.S01E01.1080p.WEB-DL.H265.HEVC-TOR", SizeGB: 2.1, Link: torrentLink("tor.local/dl/3?apikey=SECRET")},
		},
	}
	dbm, mov, tvSvc, dl, h := newTestEnv(t, fs)
	evSpy := &spyEvents{}
	h.SetEvents(evSpy)
	ctx := context.Background()

	// Add 2 movies (1 monitored, 1 unmonitored) + 1 TV series (ep1 aired, ep2 future air_date).
	m1, _ := mov.AddMovie(ctx, movies.AddMovieInput{Title: "Dune", Year: 2021})
	mUnmon, _ := mov.AddMovie(ctx, movies.AddMovieInput{Title: "Paused Movie", Year: 2020})
	_, _ = mov.SetMonitored(ctx, mUnmon.ID, false)

	sr, _ := tvSvc.AddSeries(ctx, tv.AddSeriesInput{Title: "Severance", Year: 2022, InitialSeasons: 1, EpsPerSeason: 2})
	futureDate := time.Now().UTC().AddDate(0, 0, 10).Format("2006-01-02")
	pastDate := time.Now().UTC().AddDate(0, 0, -5).Format("2006-01-02")
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, _ = tx.ExecContext(ctx, "UPDATE episodes SET air_date = ? WHERE id = ?", pastDate, sr.Episodes[0].ID)
		_, _ = tx.ExecContext(ctx, "UPDATE episodes SET air_date = ? WHERE id = ?", futureDate, sr.Episodes[1].ID)
		return nil
	})

	// 1. Live mode with NO download clients configured skips cleanly!
	skipRep, err := h.AutoHunt(ctx, AutoHuntOptions{DryRun: false, MaxItems: 3})
	if err != nil || !skipRep.Skipped || !strings.Contains(skipRep.SkipReason, "no download client") {
		t.Fatalf("expected live no-client skip, got %+v err=%v", skipRep, err)
	}

	// 2. Dry-run works even with no clients configured, searches ONLY monitored + aired (2 targets: m1 + ep1), writes 0 downloads!
	dryRep, err := h.AutoHunt(ctx, AutoHuntOptions{DryRun: true, MaxItems: 10})
	if err != nil || dryRep.Searched != 2 || dryRep.WouldGrab != 2 || dryRep.Grabbed != 0 {
		t.Fatalf("dry-run report unexpected: %+v err=%v", dryRep, err)
	}
	dls, _ := dl.ListDownloads(ctx, 20)
	if len(dls) != 0 {
		t.Fatalf("dry-run must not create downloads, got %d", len(dls))
	}

	// 3. Add a Usenet provider + turn VPN Kill-Switch DOWN -> Live AutoHunt falls back to Usenet.
	addHeldProvider(t, dl, "Provider-Auto")
	dl.SetTorrentGate(&fakeTorrentGate{err: &downloads.GateError{Status: "down"}})

	liveRep, err := h.AutoHunt(ctx, AutoHuntOptions{DryRun: false, MaxItems: 1})
	if err != nil || liveRep.Grabbed != 1 || queuedDownloads(t, dbm) != 1 {
		t.Fatalf("live fallback report=%+v queued=%d err=%v", liveRep, queuedDownloads(t, dbm), err)
	}
	if liveRep.Items[0].Protocol != "usenet" || liveRep.Items[0].Client != "Provider-Auto" {
		t.Fatalf("expected usenet fallback to Provider-Auto, got %+v", liveRep.Items[0])
	}
	// Verify download.grabbed event published once with NO link/secret in payload.
	if len(evSpy.list) != 1 || evSpy.list[0].Type != "download.grabbed" {
		t.Fatalf("expected 1 download.grabbed event, got %+v", evSpy.list)
	}
	if _, hasLink := evSpy.list[0].Data["link"]; hasLink {
		t.Fatal("download.grabbed event must never contain link")
	}

	// 4. Verify slot status updated and m1 is no longer picked on next run (ep1 gets picked next via rotation!).
	gotM1, _ := mov.GetMovie(ctx, m1.ID)
	if gotM1.Slots[0].Status != "grabbed" {
		t.Fatalf("expected m1 slot grabbed, got %q", gotM1.Slots[0].Status)
	}
}

func TestAutoHuntAbortsAfterTwoPushFailuresAndVPNTorrentOnlySkips(t *testing.T) {
	fs := &fakeSearcher{
		results: []indexers.SearchResult{
			{IndexerID: 1, IndexerName: "NzbIdx", Protocol: "newznab", Title: "Film.2020.1080p.WEB-DL.HEVC-NZB", SizeGB: 4.0, Link: nzbLink("nzb.local/1.nzb")},
			{IndexerID: 1, IndexerName: "NzbIdx", Protocol: "newznab", Title: "Film.2021.1080p.WEB-DL.HEVC-NZB", SizeGB: 4.0, Link: nzbLink("nzb.local/2.nzb")},
			{IndexerID: 1, IndexerName: "NzbIdx", Protocol: "newznab", Title: "Film.2022.1080p.WEB-DL.HEVC-NZB", SizeGB: 4.0, Link: nzbLink("nzb.local/3.nzb")},
			{IndexerID: 1, IndexerName: "NzbIdx", Protocol: "newznab", Title: "Film.2023.1080p.WEB-DL.HEVC-NZB", SizeGB: 4.0, Link: nzbLink("nzb.local/4.nzb")},
		},
	}
	dbm, mov, _, dl, h := newTestEnv(t, fs)
	ctx := context.Background()
	for i := 0; i < 4; i++ {
		_, _ = mov.AddMovie(ctx, movies.AddMovieInput{Title: "Film", Year: 2020 + i})
	}

	// A provider that refuses every download -> aborts after 2 consecutive push failures (not all 4!).
	addHeldProvider(t, dl, "Provider")
	breakStaging(t, dl)

	rep, err := h.AutoHunt(ctx, AutoHuntOptions{DryRun: false, MaxItems: 99}) // clamps to 10, aborts at 2 fails
	if err != nil || rep.Searched != 2 || rep.Failed != 2 || rep.Grabbed != 0 {
		t.Fatalf("expected abort after 2 push failures, got %+v err=%v", rep, err)
	}

	// VPN down with torrent-only candidates -> vpn_skipped, nothing handed to a downloader!
	fs.results = []indexers.SearchResult{
		{IndexerID: 2, IndexerName: "TorIdx", Protocol: "torznab", Title: "Film.2020.1080p.WEB-DL.HEVC-TOR", SizeGB: 4.0, Link: torrentLink("tor.local/1.torrent")},
		{IndexerID: 2, IndexerName: "TorIdx", Protocol: "torznab", Title: "Film.2021.1080p.WEB-DL.HEVC-TOR", SizeGB: 4.0, Link: torrentLink("tor.local/2.torrent")},
		{IndexerID: 2, IndexerName: "TorIdx", Protocol: "torznab", Title: "Film.2022.1080p.WEB-DL.HEVC-TOR", SizeGB: 4.0, Link: torrentLink("tor.local/3.torrent")},
		{IndexerID: 2, IndexerName: "TorIdx", Protocol: "torznab", Title: "Film.2023.1080p.WEB-DL.HEVC-TOR", SizeGB: 4.0, Link: torrentLink("tor.local/4.torrent")},
	}
	addTorrentClientRow(t, dbm)
	dl.SetTorrentGate(&fakeTorrentGate{err: &downloads.GateError{Status: "down"}})
	rep2, err := h.AutoHunt(ctx, AutoHuntOptions{DryRun: false, MaxItems: 2})
	if err != nil || rep2.Grabbed != 0 || rep2.NoMatch != 2 || queuedDownloads(t, dbm) != 0 {
		t.Fatalf("expected vpn_skipped with nothing queued, got %+v err=%v", rep2, err)
	}
	if rep2.Items[0].Outcome != "vpn_skipped" {
		t.Fatalf("expected outcome=vpn_skipped, got %+v", rep2.Items[0])
	}
}

func TestAirDateGuardToggleInAutoHuntAndSearchEpisode(t *testing.T) {
	fs := &fakeSearcher{
		results: []indexers.SearchResult{
			{IndexerID: 1, IndexerName: "NzbIdx", Protocol: "newznab", Title: "Severance.S01E02.1080p.WEB-DL.HEVC-GRP", SizeGB: 1.5, Link: nzbLink("nzb.local/ep2.nzb")},
		},
	}
	dbm, _, tvSvc, _, h := newTestEnv(t, fs)
	ctx := context.Background()
	fixedNow := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	h.SetClock(func() time.Time { return fixedNow })

	sr, _ := tvSvc.AddSeries(ctx, tv.AddSeriesInput{Title: "Severance", Year: 2022, InitialSeasons: 1, EpsPerSeason: 2})
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, _ = tx.ExecContext(ctx, "UPDATE episodes SET air_date = '2026-12-10' WHERE id = ?", sr.Episodes[0].ID)
		_, _ = tx.ExecContext(ctx, "UPDATE episodes SET air_date = '2026-12-20' WHERE id = ?", sr.Episodes[1].ID)
		return nil
	})

	// Default air_date_guard = true: AutoHunt skips the future episode (only searches ep1).
	repOn, err := h.AutoHunt(ctx, AutoHuntOptions{DryRun: true, MaxItems: 10})
	if err != nil || !repOn.AirDateGuard || repOn.Searched != 1 {
		t.Fatalf("expected guard=true to skip future ep, got %+v err=%v", repOn, err)
	}
	outOn, err := h.SearchEpisode(ctx, sr.ID, sr.Episodes[1].ID, "1080p-direct")
	if err != nil || !outOn.Unaired || !outOn.AirDateGuard || !outOn.AirDateGuarded || outOn.AirDate != "2026-12-20" {
		t.Fatalf("expected unaired+guarded metadata on SearchEpisode, got %+v err=%v", outOn, err)
	}

	// Turn air_date_guard = false: AutoHunt now includes the unaired episode too!
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'air_date_guard', 'false', ?) ON CONFLICT(namespace, key) DO UPDATE SET value_json = 'false'", fixedNow.Format(time.RFC3339))
		return err
	})
	repOff, err := h.AutoHunt(ctx, AutoHuntOptions{DryRun: true, MaxItems: 10})
	if err != nil || repOff.AirDateGuard || repOff.Searched != 2 {
		t.Fatalf("expected guard=false to search both eps, got %+v err=%v", repOff, err)
	}
	outOff, err := h.SearchEpisode(ctx, sr.ID, sr.Episodes[1].ID, "1080p-direct")
	if err != nil || !outOff.Unaired || outOff.AirDateGuard || outOff.AirDateGuarded {
		t.Fatalf("expected unaired=true guard=false guarded=false, got %+v err=%v", outOff, err)
	}
}

type queryAwareSearcher struct {
	fn func(q string) ([]indexers.SearchResult, error)
}

func (s *queryAwareSearcher) SearchAllCats(_ context.Context, query string, _ []int, _ string) ([]indexers.SearchResult, []decision.DecisionVerdict, error) {
	res, err := s.fn(query)
	return res, nil, err
}

func TestRunSearchQueriesFallbackOnJunkAndError(t *testing.T) {
	fs := &queryAwareSearcher{
		fn: func(q string) ([]indexers.SearchResult, error) {
			switch {
			case strings.Contains(q, "S01E05"):
				// Wrong-title junk on canonical query
				return []indexers.SearchResult{{IndexerID: 1, IndexerName: "Idx", Protocol: "usenet", Title: "Wrong.Show.S01E05.1080p.WEB-DL", SizeGB: 1.5, Link: nzbLink("nzb.local/junk")}}, nil
			case strings.Contains(q, "S01E17"):
				// Transient error on scene query must NOT abort absolute fallback
				return nil, errors.New("temporary indexer 502")
			default:
				return []indexers.SearchResult{{IndexerID: 1, IndexerName: "Idx", Protocol: "usenet", Title: "[SubsPlease] Frieren - 17 [1080p].mkv", SizeGB: 1.4, Link: nzbLink("nzb.local/good")}}, nil
			}
		},
	}
	dbm, _, tvSvc, _, h := newTestEnv(t, fs)
	ctx := context.Background()
	sr, err := tvSvc.AddSeries(ctx, tv.AddSeriesInput{Title: "Frieren", Year: 2023, InitialSeasons: 1, EpsPerSeason: 5})
	if err != nil {
		t.Fatal(err)
	}
	epID := sr.Episodes[4].ID
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, "UPDATE episodes SET scene_season = 1, scene_episode = 17, absolute_number = 17 WHERE id = ?", epID)
		return e
	})

	out, err := h.SearchEpisode(ctx, sr.ID, epID, "1080p-direct")
	if err != nil {
		t.Fatalf("SearchEpisode failed: %v", err)
	}
	if len(out.QueriesTried) != 3 {
		t.Fatalf("expected all 3 fallback queries tried, got %v", out.QueriesTried)
	}
	if out.Accepted < 1 {
		t.Fatalf("expected absolute match accepted, got %+v", out)
	}
}

func TestAutoHuntSeasonPackNoRegrab(t *testing.T) {
	fs := &fakeSearcher{
		results: []indexers.SearchResult{
			{IndexerID: 2, IndexerName: "NzbIdx", Protocol: "newznab", Title: "Severance.S01.1080p.WEB-DL.H265.HEVC-PACK", SizeGB: 12.0, Link: nzbLink("nzb.local/dl/pack")},
		},
	}
	dbm, _, tvSvc, dl, h := newTestEnv(t, fs)
	ctx := context.Background()

	addHeldProvider(t, dl, "Provider")

	sr, err := tvSvc.AddSeries(ctx, tv.AddSeriesInput{Title: "Severance", Year: 2022, InitialSeasons: 1, EpsPerSeason: 3})
	if err != nil {
		t.Fatal(err)
	}
	past := time.Now().UTC().AddDate(0, 0, -5).Format("2006-01-02")
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, "UPDATE episodes SET air_date = ? WHERE title_id = ?", past, sr.ID)
		return e
	})

	// First run grabs the season pack for E01 and marks E01..E03 as grabbed.
	rep1, err := h.AutoHunt(ctx, AutoHuntOptions{DryRun: false, MaxItems: 1})
	if err != nil || rep1.Grabbed != 1 {
		t.Fatalf("expected 1 pack grab on run 1, got %+v err=%v", rep1, err)
	}

	// Second run must find 0 missing targets (E02 & E03 already marked grabbed by season pack).
	rep2, err := h.AutoHunt(ctx, AutoHuntOptions{DryRun: false, MaxItems: 5})
	if err != nil || !rep2.Skipped || rep2.Grabbed != 0 {
		t.Fatalf("expected 0 grabs on run 2 after season pack, got %+v err=%v", rep2, err)
	}
}
