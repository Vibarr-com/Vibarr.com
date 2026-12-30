package requests_test

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/metadata"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/requests"
	"github.com/vibarr/vibarr/internal/tv"
)

type scopedSyncTVSource struct{}

func (scopedSyncTVSource) TVDetails(_ context.Context, id int64) (*metadata.TVDetails, error) {
	return &metadata.TVDetails{TMDBID: id, Name: "Scoped Show", Year: 2020, Seasons: []metadata.TVSeasonStub{
		{SeasonNumber: 1, EpisodeCount: 6}, {SeasonNumber: 2, EpisodeCount: 6}, {SeasonNumber: 3, EpisodeCount: 6},
	}}, nil
}

func (scopedSyncTVSource) TVSeason(_ context.Context, _ int64, season int) (*metadata.TVSeason, error) {
	out := &metadata.TVSeason{SeasonNumber: season}
	for e := 1; e <= 6; e++ {
		out.Episodes = append(out.Episodes, metadata.TVEpisode{SeasonNumber: season, EpisodeNumber: e, Name: fmt.Sprintf("Episode %d", e), AirDate: "2020-01-01"})
	}
	return out, nil
}
func (scopedSyncTVSource) FindTVByTVDB(context.Context, int64) (int64, error) {
	return 0, metadata.ErrTMDBNotFound
}
func (scopedSyncTVSource) ResolveTVID(context.Context, string, int) (int64, error) {
	return 0, metadata.ErrTMDBNotFound
}

func TestSeasonRequestScopePreservedOnLaterSync(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	tvSvc := tv.NewService(dbm)
	svc := requests.NewService(dbm, movies.NewService(dbm), tvSvc)

	// Simulate the post-approval sync being skipped (e.g., busy queue or temporary lookup failure).
	var seriesID int64
	svc.OnApprovedAddWithScope = func(_ string, titleID int64, _ bool, _ []requests.RequestTarget) { seriesID = titleID }

	owner := requests.Requester{UserID: 1, Username: "owner", Role: "owner", IsOwner: true}
	res, err := svc.SubmitWorkflow(ctx, owner, requests.CreateInput{
		MediaType: "tv", TMDBID: 4242, Title: "Scoped Show", Year: 2020,
		Targets: []requests.RequestTarget{{Scope: "season", SeasonNumber: 3}},
	}, requests.Gates{})
	if err != nil || !res.AutoApproved || seriesID == 0 {
		t.Fatalf("approve: auto=%v series=%d err=%v", res.AutoApproved, seriesID, err)
	}

	if _, err := tvSvc.Sync(ctx, scopedSyncTVSource{}, seriesID, tv.SyncOptions{}); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	var wanted, unwanted int
	_ = dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM episodes WHERE title_id = ? AND monitored = 1 AND season_number = 3", seriesID).Scan(&wanted)
	_ = dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM episodes WHERE title_id = ? AND monitored = 1 AND season_number <> 3", seriesID).Scan(&unwanted)
	if wanted != 6 || unwanted != 0 {
		t.Fatalf("season-3-only request after later sync: season 3 monitored=%d (want 6), other seasons monitored=%d (want 0)", wanted, unwanted)
	}

	// A normal whole-series show added directly by the owner must still monitor every season.
	whole, err := tvSvc.AddSeries(ctx, tv.AddSeriesInput{Title: "Whole Show", Year: 2020, TMDBID: 4243})
	if err != nil {
		t.Fatalf("AddSeries: %v", err)
	}
	if _, err := tvSvc.Sync(ctx, scopedSyncTVSource{}, whole.ID, tv.SyncOptions{}); err != nil {
		t.Fatalf("Sync whole show: %v", err)
	}
	var wholeMonitored int
	_ = dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM episodes WHERE title_id = ? AND monitored = 1", whole.ID).Scan(&wholeMonitored)
	if wholeMonitored != 18 {
		t.Fatalf("whole-series show monitored=%d, want 18", wholeMonitored)
	}
}
