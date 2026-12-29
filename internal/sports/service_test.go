package sports_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/sports"
	"github.com/vibarr/vibarr/internal/tv"
)

func TestBuildQueries(t *testing.T) {
	// 1. NFL matchup
	nfl := sports.Event{
		Sport:        "football",
		League:       "NFL",
		EventDate:    "2026-12-07",
		Participants: "Chiefs vs. Bills!",
		RoundLabel:   "Week 14",
	}
	q1 := sports.BuildQueries(nfl)
	if len(q1) < 3 {
		t.Fatalf("expected >=3 queries, got %v", q1)
	}
	if q1[0] != "NFL 2026 12 07 Chiefs Bills" {
		t.Fatalf("unexpected primary NFL query: %q", q1[0])
	}
	if q1[1] != "NFL 2026 Week 14" {
		t.Fatalf("unexpected secondary NFL query: %q", q1[1])
	}

	// 2. F1 alias + round
	f1 := sports.Event{
		Sport:      "f1",
		League:     "Formula 1",
		EventDate:  "2026-11-22",
		RoundLabel: "Round 21 Las Vegas GP",
	}
	q2 := sports.BuildQueries(f1)
	if q2[0] != "Formula1 2026 Round 21 Las Vegas GP" {
		t.Fatalf("expected Formula1 alias query, got %q", q2[0])
	}

	// 3. UFC numbered event + override first + 120-char cap
	ufc := sports.Event{
		Sport:       "mma",
		League:      "UFC",
		EventDate:   "2026-12-12",
		RoundLabel:  "UFC 310",
		SearchQuery: "UFC.310.Custom.Override " + strings.Repeat("A", 140),
	}
	q3 := sports.BuildQueries(ufc)
	if !strings.HasPrefix(q3[0], "UFC 310 Custom Override") {
		t.Fatalf("expected override first with stripped punctuation, got %q", q3[0])
	}
	if len(q3[0]) > 120 {
		t.Fatalf("expected query capped at 120 chars, got %d", len(q3[0]))
	}
	foundUFC310 := false
	for _, q := range q3 {
		if q == "UFC 310" {
			foundUFC310 = true
		}
	}
	if !foundUFC310 {
		t.Fatalf("expected UFC 310 round query in %v", q3)
	}
}

func TestEventSearchRankingGrabAndTitlesIsolation(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	var seenCat string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenCat = r.URL.Query().Get("cat")
		w.Header().Set("Content-Type", "application/xml")
		fmt.Fprint(w, `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel>
  <item>
    <title>NFL.2026.12.07.Chiefs.vs.Bills.1080p.WEB-DL.x264</title>
    <link>https://indexer.local/dl/1</link>
    <enclosure length="4294967296" type="application/x-bittorrent" />
  </item>
  <item>
    <title>NFL.2026.11.01.Chiefs.vs.Bills.1080p.WEB-DL.x264</title>
    <link>https://indexer.local/dl/2</link>
    <enclosure length="4294967296" type="application/x-bittorrent" />
  </item>
  <item>
    <title>NFL.2026.12.07.Chiefs.vs.Bills.BLOCKED.1080p.WEB-DL.x264</title>
    <link>https://indexer.local/dl/3</link>
    <enclosure length="4294967296" type="application/x-bittorrent" />
  </item>
</channel></rss>`)
	}))
	defer ts.Close()

	ctx := context.Background()
	movSvc := movies.NewService(dbm)
	tvSvc := tv.NewService(dbm)
	idxSvc := indexers.NewService(dbm, movSvc)
	dlSvc := downloads.NewService(dbm)
	spSvc := sports.NewService(dbm, idxSvc, dlSvc)

	if _, err := idxSvc.Add(ctx, indexers.AddIndexerInput{
		Name: "SportsTest", Protocol: "torznab", BaseURL: ts.URL, APIKey: "k",
	}); err != nil {
		t.Fatalf("add indexer: %v", err)
	}
	// Blocklist the 3rd release
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			"INSERT INTO release_blocklist (release_title, indexer_name, media_type, reason, created_at) VALUES (?, 'SportsTest', 'event', 'bad rip', '2026-12-10T00:00:00Z')",
			"NFL.2026.12.07.Chiefs.vs.Bills.BLOCKED.1080p.WEB-DL.x264",
		)
		return err
	}); err != nil {
		t.Fatalf("add blocklist: %v", err)
	}

	ev, err := spSvc.Create(ctx, sports.CreateInput{
		Sport:        "football",
		League:       "NFL",
		EventDate:    "2026-12-07",
		Participants: "Chiefs vs Bills",
		RoundLabel:   "Week 14",
		ProfileID:    "1080p-direct",
	})
	if err != nil {
		t.Fatalf("Create event: %v", err)
	}

	// Titles isolation: movies and TV must NOT see this event, and DeleteMovie must return ErrNoRows
	movs, _ := movSvc.ListMovies(ctx)
	tvs, _ := tvSvc.ListSeries(ctx)
	if len(movs) != 0 || len(tvs) != 0 {
		t.Fatalf("event leaked into movies (%d) or tv (%d)", len(movs), len(tvs))
	}
	if err := movSvc.DeleteMovie(ctx, ev.ID); err != sql.ErrNoRows {
		t.Fatalf("expected ErrNoRows deleting event via DeleteMovie, got %v", err)
	}

	outcome, err := spSvc.Search(ctx, ev.ID)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if seenCat != "5000,5060" {
		t.Fatalf("expected cat=5000,5060 sent to indexer, got %q", seenCat)
	}
	if len(outcome.Candidates) != 3 {
		t.Fatalf("expected 3 candidates returned, got %d", len(outcome.Candidates))
	}
	var accepted []sports.Candidate
	for _, c := range outcome.Candidates {
		if c.RejectedReason == "" {
			accepted = append(accepted, c)
		}
	}
	if len(accepted) != 1 {
		t.Fatalf("expected exactly 1 accepted candidate (right date & not blocklisted), got %d: %+v", len(accepted), outcome.Candidates)
	}
	if !strings.Contains(accepted[0].ReleaseTitle, "2026.12.07") {
		t.Fatalf("unexpected accepted candidate: %+v", accepted[0])
	}

	// Unknown candidate_id -> ErrNoRows
	if _, _, err := spSvc.GrabCandidate(ctx, ev.ID, 999999); err != sql.ErrNoRows {
		t.Fatalf("expected ErrNoRows for unknown candidate_id, got %v", err)
	}

	// Valid candidate_id -> creates download & marks event grabbed
	dl, _, err := spSvc.GrabCandidate(ctx, ev.ID, accepted[0].ID)
	if err != nil {
		t.Fatalf("GrabCandidate: %v", err)
	}
	if dl.State != "grabbed" || dl.TitleID == nil || *dl.TitleID != ev.ID {
		t.Fatalf("unexpected download created: %+v", dl)
	}
	updated, _ := spSvc.Get(ctx, ev.ID)
	if updated.Status != "grabbed" {
		t.Fatalf("expected event status=grabbed, got %q", updated.Status)
	}
}

type denyTorrentGate struct{}

func (denyTorrentGate) CheckTorrent(_ context.Context, _, _ string) error {
	return &downloads.GateError{Status: "down"}
}

func TestSportsGrabHardeningF11(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	ctx := context.Background()
	movSvc := movies.NewService(dbm)
	idxSvc := indexers.NewService(dbm, movSvc)
	dlSvc := downloads.NewService(dbm)
	dlSvc.SetTorrentGate(denyTorrentGate{})
	spSvc := sports.NewService(dbm, idxSvc, dlSvc)

	ev, err := spSvc.Create(ctx, sports.CreateInput{
		Sport: "f1", League: "F1", EventDate: "2026-12-07", RoundLabel: "Abu Dhabi GP",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	insertCand := func(title, link, proto string, age time.Duration) int64 {
		var cid int64
		ts := time.Now().UTC().Add(-age).Format(time.RFC3339Nano)
		_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
			return tx.QueryRowContext(ctx,
				"INSERT INTO sports_event_candidates (title_id, indexer_id, indexer_name, release_title, link, protocol, size_gb, score, rejected_reason, created_at) "+
					"VALUES (?, 1, 'Idx', ?, ?, ?, 4.0, 90, '', ?) RETURNING id",
				ev.ID, title, link, proto, ts,
			).Scan(&cid)
		})
		return cid
	}

	// 1. Stale (>30m) candidate rejected with ErrCandidateStale
	staleID := insertCand("F1.Stale.1080p", "https://idx.local/1", "nzb", 31*time.Minute)
	if _, _, err := spSvc.GrabCandidate(ctx, ev.ID, staleID); !errors.Is(err, sports.ErrCandidateStale) {
		t.Fatalf("expected ErrCandidateStale, got %v", err)
	}

	// 2. Grab-time blocklist re-check rejects candidate added to blocklist after search
	blID := insertCand("F1.Blocklisted.1080p", "https://idx.local/2", "nzb", time.Minute)
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			"INSERT INTO release_blocklist (release_title, indexer_name, media_type, reason, created_at) VALUES (?, 'Idx', 'movie', 'bad', ?)",
			"F1.Blocklisted.1080p", time.Now().UTC().Format(time.RFC3339),
		)
		return err
	})
	if _, _, err := spSvc.GrabCandidate(ctx, ev.ID, blID); !errors.Is(err, sports.ErrCandidateBlocklisted) {
		t.Fatalf("expected ErrCandidateBlocklisted, got %v", err)
	}

	// 3. Unknown protocol rejected
	unkID := insertCand("F1.UnknownProto.1080p", "https://idx.local/3", "gopher", time.Minute)
	if _, _, err := spSvc.GrabCandidate(ctx, ev.ID, unkID); err == nil {
		t.Fatal("expected unknown protocol to fail")
	}

	// 4. Hygiene-blocked (.exe) download does NOT mark sports event as grabbed
	exeID := insertCand("F1.Setup.exe", "https://idx.local/4", "nzb", time.Minute)
	dlExe, _, err := spSvc.GrabCandidate(ctx, ev.ID, exeID)
	if err != nil || dlExe.State != "blocked" {
		t.Fatalf("expected blocked download for .exe, got %+v err=%v", dlExe, err)
	}
	evAfterExe, _ := spSvc.Get(ctx, ev.ID)
	if evAfterExe.Status == "grabbed" {
		t.Fatalf("hygiene-blocked grab must not mark event grabbed, got %q", evAfterExe.Status)
	}

	// 5. Protocol "nzb" normalizes to usenet, bypasses the torrent kill switch and reaches the built-in Usenet downloader.
	dlSvc.SetNativeStagingDir(t.TempDir())
	provider, err := dlSvc.AddClient(ctx, downloads.AddClientInput{
		Name: "Provider", Kind: downloads.ClientKindVibarrUsenet, BaseURL: "nntps://news.example.invalid:563",
		Username: "user", Secret: "provider-secret",
	})
	if err != nil {
		t.Fatalf("AddClient: %v", err)
	}
	if _, err := dlSvc.ControlBulk(ctx, provider.ID, "pause_all"); err != nil {
		t.Fatalf("hold the built-in Usenet engine: %v", err)
	}
	defer dlSvc.Close()

	relSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><nzb xmlns="http://www.newzbin.com/DTD/2003/nzb"><file poster="p" date="1" subject="sample.mkv (1/1)"><groups><group>alt.binaries.test</group></groups><segments><segment bytes="1" number="1">sample@example.invalid</segment></segments></file></nzb>`)
	}))
	defer relSrv.Close()
	nzbID := insertCand("F1.2026.Abu.Dhabi.1080p.WEB-DL", relSrv.URL+"/5", "nzb", time.Minute)
	dlNZB, disp, err := spSvc.GrabCandidate(ctx, ev.ID, nzbID)
	if err != nil || dlNZB.Protocol != "usenet" || !disp.Dispatched || !strings.HasPrefix(disp.ExternalID, "vibarr_nzb_") {
		t.Fatalf("expected nzb normalized to usenet & dispatched to the built-in Usenet downloader, got dl=%+v disp=%+v err=%v", dlNZB, disp, err)
	}
}
