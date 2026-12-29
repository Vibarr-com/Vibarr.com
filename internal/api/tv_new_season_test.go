package api

import (
	"context"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/metadata"
	"github.com/vibarr/vibarr/internal/requests"
	"github.com/vibarr/vibarr/internal/tv"
)

func countEpisodes(t *testing.T, dbm *db.Manager, seriesID int64, where string) int {
	t.Helper()
	var n int
	if err := dbm.Main.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM episodes WHERE title_id = ? AND "+where, seriesID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A season announced after the show was added is not in the episode list yet. Approving a request
// for it must fetch the list, or there is nothing to search for.
func TestApprovedNewSeasonOfAnExistingSeriesIsFetched(t *testing.T) {
	ctx := context.Background()
	srv, dbm, src := newScopedRequestServer(t)
	src.down.Store(false)
	src.seasons.Store(2)
	sr, err := srv.tv.AddSeries(ctx, tv.AddSeriesInput{Title: "Scoped Show", Year: 2020, TMDBID: 4242})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.syncTV(ctx, src, sr.ID, tv.SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	src.seasons.Store(3)
	rq, err := srv.requests.Create(ctx, "scopeowner", requests.CreateInput{MediaType: "tv", TMDBID: 4242, Title: "Scoped Show", Year: 2020,
		Targets: []requests.RequestTarget{{Scope: "season", SeasonNumber: 3}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.requests.Approve(ctx, rq.ID); err != nil {
		t.Fatal(err)
	}
	srv.tvSyncWG.Wait()
	if n := countEpisodes(t, dbm, sr.ID, "season_number = 3 AND monitored = 1"); n != 3 {
		t.Fatalf("season 3 has %d monitored episodes, want 3", n)
	}
}

// goneTVSource fails for one show, as when TMDB removed it.
type goneTVSource struct {
	*switchableTVSource
	gone  int64
	asked []int64
}

func (s *goneTVSource) TVDetails(ctx context.Context, id int64) (*metadata.TVDetails, error) {
	s.asked = append(s.asked, id)
	if id == s.gone {
		return nil, metadata.ErrTMDBNotFound
	}
	return s.switchableTVSource.TVDetails(ctx, id)
}

func TestSeriesGetNewSeasonsWithoutBeingAddedAgain(t *testing.T) {
	ctx := context.Background()
	srv, dbm, base := newScopedRequestServer(t)
	base.down.Store(false)
	base.seasons.Store(2)
	src := &goneTVSource{switchableTVSource: base, gone: 1}
	srv.SetTVSyncSourceForTest(src)
	now := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	ids := map[int64]int64{}
	for i, tmdb := range []int64{1, 2, 3, 4} {
		sr, err := srv.tv.AddSeries(ctx, tv.AddSeriesInput{Title: "Show " + string(rune('A'+i)), Year: 2020, TMDBID: tmdb})
		if err != nil {
			t.Fatal(err)
		}
		ids[tmdb] = sr.ID
		if tmdb != src.gone {
			if _, err := srv.syncTV(ctx, src, sr.ID, tv.SyncOptions{}); err != nil {
				t.Fatal(err)
			}
		} else if _, err := dbm.Main.ExecContext(ctx, "INSERT OR IGNORE INTO episodes (title_id, season_number, episode_number, name, status, created_at, updated_at) VALUES (?, 1, 1, '', 'missing', '', '')", sr.ID); err != nil {
			t.Fatal(err)
		}
	}
	// 1 and 2 were read days ago, 3 an hour ago, and nothing of 4 is watched for.
	for tmdb, at := range map[int64]time.Time{1: now.Add(-72 * time.Hour), 2: now.Add(-48 * time.Hour), 3: now.Add(-time.Hour), 4: now.Add(-72 * time.Hour)} {
		if _, err := dbm.Main.ExecContext(ctx, "UPDATE titles SET meta_synced_at = ? WHERE id = ?", at.Format(time.RFC3339Nano), ids[tmdb]); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		"UPDATE episodes SET monitored = 0 WHERE title_id = (SELECT id FROM titles WHERE tmdb_id = 4)",
		"UPDATE episodes SET monitored = 0 WHERE title_id = (SELECT id FROM titles WHERE tmdb_id = 2) AND season_number = 1 AND episode_number = 2",
		"UPDATE titles SET updated_at = '2020-01-01T00:00:00Z' WHERE tmdb_id = 2",
		"INSERT INTO episodes (title_id, season_number, episode_number, name, status, created_at, updated_at) SELECT id, 1, 99, 'Bonus', 'missing', '', '' FROM titles WHERE tmdb_id = 2",
	} {
		if _, err := dbm.Main.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	base.seasons.Store(3)
	src.asked = nil

	notBefore := map[int64]time.Time{}
	srv.refreshStaleSeries(ctx, notBefore, now, 1)
	srv.refreshStaleSeries(ctx, notBefore, now, 1)
	if n := countEpisodes(t, dbm, ids[2], "season_number = 3 AND monitored = 1"); n != 3 {
		t.Fatalf("the new season has %d monitored episodes, want 3 (asked for %v)", n, src.asked)
	}
	if n := countEpisodes(t, dbm, ids[2], "season_number = 1 AND episode_number = 2 AND monitored = 0"); n != 1 {
		t.Fatal("an episode the owner switched off was switched on again")
	}
	if n := countEpisodes(t, dbm, ids[2], "episode_number = 99"); n != 1 {
		t.Fatal("an episode TMDB does not list was removed without anyone asking")
	}
	var changed string
	if err := dbm.Main.QueryRowContext(ctx, "SELECT updated_at FROM titles WHERE id = ?", ids[2]).Scan(&changed); err != nil || changed != "2020-01-01T00:00:00Z" {
		t.Fatalf("the daily refresh made the show look recently changed: %q (%v)", changed, err)
	}
	srv.refreshStaleSeries(ctx, notBefore, now, 25)
	for tmdb, why := range map[int64]string{3: "read an hour ago", 4: "not watched for"} {
		if n := countEpisodes(t, dbm, ids[tmdb], "season_number = 3"); n != 0 {
			t.Fatalf("show %d was fetched although it was %s", tmdb, why)
		}
	}

	// A show that TMDB could not answer for is asked for again hours later, not a day later.
	base.seasons.Store(4)
	base.down.Store(true)
	if _, err := dbm.Main.ExecContext(ctx, "UPDATE titles SET meta_synced_at = ? WHERE id = ?", now.Add(-48*time.Hour).Format(time.RFC3339Nano), ids[2]); err != nil {
		t.Fatal(err)
	}
	srv.refreshStaleSeries(ctx, notBefore, now, 25)
	base.down.Store(false)
	srv.refreshStaleSeries(ctx, notBefore, now.Add(tvRefreshRetry), 25)
	if n := countEpisodes(t, dbm, ids[2], "season_number = 4"); n != 3 {
		t.Fatalf("season 4 has %d episodes after TMDB came back, want 3", n)
	}
}
