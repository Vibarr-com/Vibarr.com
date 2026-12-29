package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
	"github.com/vibarr/vibarr/internal/metadata"
	"github.com/vibarr/vibarr/internal/requests"
	"github.com/vibarr/vibarr/internal/tv"
)

// switchableTVSource lists three episodes per season and can be made unreachable.
type switchableTVSource struct {
	down    atomic.Bool
	seasons atomic.Int32
}

func (s *switchableTVSource) TVDetails(ctx context.Context, id int64) (*metadata.TVDetails, error) {
	if s.down.Load() {
		return nil, metadata.ErrTMDBUnavailable
	}
	d := &metadata.TVDetails{TMDBID: id, Name: "Scoped Show", Year: 2020}
	for n := 1; n <= int(s.seasons.Load()); n++ {
		d.Seasons = append(d.Seasons, metadata.TVSeasonStub{SeasonNumber: n, EpisodeCount: 3})
	}
	return d, nil
}

func (s *switchableTVSource) TVSeason(ctx context.Context, id int64, season int) (*metadata.TVSeason, error) {
	if s.down.Load() {
		return nil, metadata.ErrTMDBUnavailable
	}
	eps := make([]metadata.TVEpisode, 0, 3)
	for i := 1; i <= 3; i++ {
		eps = append(eps, metadata.TVEpisode{SeasonNumber: season, EpisodeNumber: i, Name: fmt.Sprintf("S%dE%d", season, i), AirDate: "2020-01-01"})
	}
	return &metadata.TVSeason{SeasonNumber: season, Episodes: eps}, nil
}

func (s *switchableTVSource) FindTVByTVDB(ctx context.Context, tvdbID int64) (int64, error) {
	return 0, metadata.ErrTMDBNotFound
}

func (s *switchableTVSource) ResolveTVID(ctx context.Context, title string, year int) (int64, error) {
	return 4242, nil
}

func newScopedRequestServer(t *testing.T) (*Server, *db.Manager, *switchableTVSource) {
	t.Helper()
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
	if _, err := authSvc.CreateOwner(ctx, "scopeowner", fmt.Sprintf("Aa1!%d", time.Now().UnixNano())); err != nil {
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
	src := &switchableTVSource{}
	src.seasons.Store(3)
	src.down.Store(true)
	srv.SetTVSyncSourceForTest(src)
	return srv, dbm, src
}

// A series added by an approved "season 3 only" request whose first episode-list fetch failed
// must not start watching every season when the list is fetched later. Once the owner watches
// more than the request asked for, later fetches follow the normal rule again.
func TestSyncKeepsApprovedRequestScope(t *testing.T) {
	ctx := context.Background()
	srv, dbm, src := newScopedRequestServer(t)

	rq, err := srv.requests.Create(ctx, "scopeowner", requests.CreateInput{MediaType: "tv", TMDBID: 4242, Title: "Scoped Show", Year: 2020,
		Targets: []requests.RequestTarget{{Scope: "season", SeasonNumber: 3}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.requests.Approve(ctx, rq.ID); err != nil {
		t.Fatal(err)
	}
	srv.tvSyncWG.Wait()
	var seriesID int64
	if err := dbm.ReadMain().QueryRowContext(ctx, "SELECT id FROM titles WHERE media_type = 'tv' AND tmdb_id = 4242").Scan(&seriesID); err != nil {
		t.Fatalf("series not created by approval: %v", err)
	}
	monitored := func(where string) int {
		t.Helper()
		var n int
		if err := dbm.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM episodes WHERE title_id = ? AND monitored = 1 AND "+where, seriesID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	sync := func() {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/tv/"+strconv.FormatInt(seriesID, 10)+"/sync", nil)
		req.SetPathValue("id", strconv.FormatInt(seriesID, 10))
		rec := httptest.NewRecorder()
		srv.handleSyncTV(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("sync: %d %s", rec.Code, rec.Body.String())
		}
	}

	src.down.Store(false)
	sync()
	if in, out := monitored("season_number = 3"), monitored("season_number != 3"); in != 3 || out != 0 {
		t.Fatalf("after the first fetch: season 3 monitored = %d (want 3), other seasons monitored = %d (want 0)", in, out)
	}

	if _, err := dbm.Main.ExecContext(ctx, "UPDATE episodes SET monitored = 1 WHERE title_id = ? AND season_number = 1 AND episode_number = 1", seriesID); err != nil {
		t.Fatal(err)
	}
	src.seasons.Store(4)
	sync()
	if kept, added := monitored("season_number = 1 AND episode_number = 1"), monitored("season_number = 4"); kept != 1 || added != 3 {
		t.Fatalf("after the owner widened monitoring: season 1 episode 1 monitored = %d (want 1), new season 4 monitored = %d (want 3)", kept, added)
	}
}

// Two requests for different seasons of the same new series: the first request's follow-up, running
// late, must not switch off the season the second request asked for.
func TestLateFollowUpKeepsOtherApprovedSeasons(t *testing.T) {
	ctx := context.Background()
	srv, dbm, src := newScopedRequestServer(t)
	src.down.Store(false)
	first := []requests.RequestTarget{{Scope: "season", SeasonNumber: 1}}
	for _, targets := range [][]requests.RequestTarget{first, {{Scope: "season", SeasonNumber: 2}}} {
		rq, err := srv.requests.Create(ctx, "scopeowner", requests.CreateInput{MediaType: "tv", TMDBID: 4242, Title: "Scoped Show", Year: 2020, Targets: targets})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := srv.requests.Approve(ctx, rq.ID); err != nil {
			t.Fatal(err)
		}
		srv.tvSyncWG.Wait()
	}
	var seriesID int64
	if err := dbm.ReadMain().QueryRowContext(ctx, "SELECT id FROM titles WHERE media_type = 'tv' AND tmdb_id = 4242").Scan(&seriesID); err != nil {
		t.Fatal(err)
	}
	srv.requestApprovedWithScopeAsync("tv", seriesID, true, first)
	srv.tvSyncWG.Wait()
	for season, want := range map[int]int{1: 3, 2: 3, 3: 0} {
		var n int
		if err := dbm.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM episodes WHERE title_id = ? AND monitored = 1 AND season_number = ?", seriesID, season).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != want {
			t.Errorf("season %d: %d episodes monitored, want %d", season, n, want)
		}
	}
}

// An episode the owner switched off inside an approved season stays off when the episode list is
// fetched again, while a requested season that appears later is still picked up.
func TestSyncKeepsEpisodeSwitchedOffInsideRequestedSeason(t *testing.T) {
	ctx := context.Background()
	srv, dbm, src := newScopedRequestServer(t)
	src.down.Store(false)
	rq, err := srv.requests.Create(ctx, "scopeowner", requests.CreateInput{MediaType: "tv", TMDBID: 4242, Title: "Scoped Show", Year: 2020,
		Targets: []requests.RequestTarget{{Scope: "season", SeasonNumber: 1}, {Scope: "season", SeasonNumber: 4}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.requests.Approve(ctx, rq.ID); err != nil {
		t.Fatal(err)
	}
	srv.tvSyncWG.Wait()
	var seriesID int64
	if err := dbm.ReadMain().QueryRowContext(ctx, "SELECT id FROM titles WHERE media_type = 'tv' AND tmdb_id = 4242").Scan(&seriesID); err != nil {
		t.Fatal(err)
	}
	res, err := dbm.Main.ExecContext(ctx, "UPDATE episodes SET monitored = 0 WHERE title_id = ? AND season_number = 1 AND episode_number = 2 AND monitored = 1", seriesID)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		t.Fatalf("switched off %d episodes, want 1", n)
	}

	src.seasons.Store(5)
	if _, err := srv.syncTV(ctx, src, seriesID, tv.SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	for where, want := range map[string]int{
		"season_number = 1 AND episode_number = 2":  0,
		"season_number = 1 AND episode_number != 2": 2,
		"season_number IN (2, 3, 5)":                0,
		"season_number = 4":                         3,
	} {
		var n int
		if err := dbm.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM episodes WHERE title_id = ? AND monitored = 1 AND "+where, seriesID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != want {
			t.Errorf("%s: %d monitored, want %d", where, n, want)
		}
	}
}

// A requested episode that was not listed yet is monitored once it appears, even when nothing else
// in its season is.
func TestSyncMonitorsRequestedEpisodeListedLater(t *testing.T) {
	ctx := context.Background()
	srv, dbm, src := newScopedRequestServer(t)
	src.down.Store(false)
	rq, err := srv.requests.Create(ctx, "scopeowner", requests.CreateInput{MediaType: "tv", TMDBID: 4242, Title: "Scoped Show", Year: 2020,
		Targets: []requests.RequestTarget{{Scope: "episode", SeasonNumber: 1, EpisodeNumber: 3}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.requests.Approve(ctx, rq.ID); err != nil {
		t.Fatal(err)
	}
	srv.tvSyncWG.Wait()
	var seriesID int64
	if err := dbm.ReadMain().QueryRowContext(ctx, "SELECT id FROM titles WHERE media_type = 'tv' AND tmdb_id = 4242").Scan(&seriesID); err != nil {
		t.Fatal(err)
	}
	if _, err := dbm.Main.ExecContext(ctx, "DELETE FROM episodes WHERE title_id = ? AND (season_number > 1 OR episode_number = 3)", seriesID); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.syncTV(ctx, src, seriesID, tv.SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	var wanted, others int
	if err := dbm.ReadMain().QueryRowContext(ctx,
		`SELECT COALESCE(SUM(season_number = 1 AND episode_number = 3), 0), COALESCE(SUM(season_number != 1 OR episode_number != 3), 0)
		   FROM episodes WHERE title_id = ? AND monitored = 1`, seriesID).Scan(&wanted, &others); err != nil {
		t.Fatal(err)
	}
	if wanted != 1 || others != 0 {
		t.Fatalf("requested episode monitored %d times and %d others, want 1 and 0", wanted, others)
	}
}
