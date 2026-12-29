package api

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
	"github.com/vibarr/vibarr/internal/metadata"
	"github.com/vibarr/vibarr/internal/requests"
)

type threeSeasonSource struct{}

func (threeSeasonSource) TVDetails(ctx context.Context, id int64) (*metadata.TVDetails, error) {
	return &metadata.TVDetails{TMDBID: id, Name: "Scoped Show", Year: 2020, Seasons: []metadata.TVSeasonStub{
		{SeasonNumber: 1, EpisodeCount: 3}, {SeasonNumber: 2, EpisodeCount: 3}, {SeasonNumber: 3, EpisodeCount: 3},
	}}, nil
}

func (threeSeasonSource) TVSeason(ctx context.Context, id int64, season int) (*metadata.TVSeason, error) {
	eps := make([]metadata.TVEpisode, 0, 3)
	for i := 1; i <= 3; i++ {
		eps = append(eps, metadata.TVEpisode{SeasonNumber: season, EpisodeNumber: i, Name: fmt.Sprintf("S%dE%d", season, i), AirDate: "2020-01-01"})
	}
	return &metadata.TVSeason{SeasonNumber: season, Episodes: eps}, nil
}

func (threeSeasonSource) FindTVByTVDB(ctx context.Context, tvdbID int64) (int64, error) {
	return 0, metadata.ErrTMDBNotFound
}

func (threeSeasonSource) ResolveTVID(ctx context.Context, title string, year int) (int64, error) {
	return 4242, nil
}

// An approved "season 3 only" request must still be followed up when every background slot is
// busy at the moment of approval: it waits for a slot instead of being forgotten.
func TestApprovedScopedRequestWaitsForABusySlot(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	cfg, err := config.Load("127.0.0.1", 0, filepath.Join(dir, "config"))
	if err != nil {
		t.Fatal(err)
	}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	mediaDir := filepath.Join(dir, "media")
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	authSvc := auth.NewService(dbm, 168)
	if _, err := authSvc.CreateOwner(ctx, "queueowner", fmt.Sprintf("Aa1!%d", time.Now().UnixNano())); err != nil {
		t.Fatal(err)
	}
	if _, err := dbm.Main.ExecContext(ctx,
		`INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'media_dir', ?, '2026-01-01T00:00:00Z')
		 ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json`,
		`"`+filepath.ToSlash(mediaDir)+`"`,
	); err != nil {
		t.Fatal(err)
	}
	srv := NewServer(cfg, dbm, authSvc, events.NewBus(dbm), jobs.NewQueue(dbm))
	t.Cleanup(srv.DrainAsyncWork)
	srv.SetTVSyncSourceForTest(threeSeasonSource{})

	for i := 0; i < cap(srv.tvSyncSem); i++ {
		srv.tvSyncSem <- struct{}{}
	}
	rq, err := srv.requests.Create(ctx, "queueowner", requests.CreateInput{MediaType: "tv", TMDBID: 4242, Title: "Scoped Show", Year: 2020,
		Targets: []requests.RequestTarget{{Scope: "season", SeasonNumber: 3}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.requests.Approve(ctx, rq.ID); err != nil {
		t.Fatal(err)
	}
	var seriesID int64
	if err := dbm.ReadMain().QueryRowContext(ctx, "SELECT id FROM titles WHERE media_type = 'tv' AND tmdb_id = 4242").Scan(&seriesID); err != nil {
		t.Fatalf("series not created by approval: %v", err)
	}
	for i := 0; i < cap(srv.tvSyncSem); i++ {
		<-srv.tvSyncSem
	}

	var season3, others int
	deadline := time.Now().Add(30 * time.Second)
	for {
		_ = dbm.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM episodes WHERE title_id = ? AND season_number = 3 AND monitored = 1", seriesID).Scan(&season3)
		_ = dbm.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM episodes WHERE title_id = ? AND season_number != 3 AND monitored = 1", seriesID).Scan(&others)
		if (season3 == 3 && others == 0) || time.Now().After(deadline) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if season3 != 3 || others != 0 {
		t.Fatalf("follow-up did not run after the slots freed: season 3 monitored = %d (want 3), other seasons monitored = %d (want 0)", season3, others)
	}
}
