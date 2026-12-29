package hunt

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/tv"
)

func TestHuntTitleMovieAndTVSeasonPackSkipsUndatedSyncedSeason(t *testing.T) {
	fs := &fakeSearcher{
		results: []indexers.SearchResult{
			{IndexerID: 1, IndexerName: "NzbIdx", Protocol: "newznab", Title: "Arrival.2016.1080p.WEB-DL.H265.HEVC-NZB", SizeGB: 4.2, Link: nzbLink("nzb.local/dl/movie1")},
			{IndexerID: 1, IndexerName: "NzbIdx", Protocol: "newznab", Title: "Resurrection.S01.1080p.WEB-DL.H265.HEVC-PACK", SizeGB: 9.5, Link: nzbLink("nzb.local/dl/pack1")},
			{IndexerID: 1, IndexerName: "NzbIdx", Protocol: "newznab", Title: "Resurrection.S02E01.1080p.WEB-DL.H265.HEVC-NZB", SizeGB: 1.8, Link: nzbLink("nzb.local/dl/s2e1")},
		},
	}
	dbm, mov, tvSvc, dl, h := newTestEnv(t, fs)
	ctx := context.Background()

	addHeldProvider(t, dl, "Provider")

	// 1. Movie title hunt grabs the newly added movie slot immediately.
	m, err := mov.AddMovie(ctx, movies.AddMovieInput{Title: "Arrival", Year: 2016})
	if err != nil {
		t.Fatal(err)
	}
	mRep, err := h.HuntTitle(ctx, "movie", m.ID, AutoHuntOptions{Source: "request_hunt"})
	if err != nil {
		t.Fatalf("HuntTitle movie: %v", err)
	}
	if mRep.Grabbed != 1 {
		t.Fatalf("expected 1 movie slot grabbed, got %+v", mRep)
	}
	gotM, _ := mov.GetMovie(ctx, m.ID)
	if gotM.Slots[0].Status != "grabbed" {
		t.Fatalf("expected movie slot status grabbed, got %q", gotM.Slots[0].Status)
	}

	// 2. Synced TV series: Season 1 has 4 aired episodes, Season 2 has 4 undated (TBA) episodes.
	sr, err := tvSvc.AddSeries(ctx, tv.AddSeriesInput{
		Title: "Resurrection",
		Year:  2025,
		Seasons: []tv.SeasonSpec{
			{SeasonNumber: 1, EpisodeCount: 4},
			{SeasonNumber: 2, EpisodeCount: 4},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	aired := time.Now().UTC().AddDate(0, 0, -30).Format("2006-01-02")
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE titles SET meta_synced_at = ? WHERE id = ?", now, sr.ID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "UPDATE episodes SET air_date = ? WHERE title_id = ? AND season_number = 1", aired, sr.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	tvRep, err := h.HuntTitle(ctx, "tv", sr.ID, AutoHuntOptions{Source: "request_hunt"})
	if err != nil {
		t.Fatalf("HuntTitle tv: %v", err)
	}
	if tvRep.Grabbed != 1 {
		t.Fatalf("expected 1 season-pack grab for Season 1, got %+v", tvRep)
	}
	var s1Grabbed, s2Grabbed int
	_ = dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM episodes WHERE title_id = ? AND season_number = 1 AND status = 'grabbed'", sr.ID).Scan(&s1Grabbed)
	_ = dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM episodes WHERE title_id = ? AND season_number = 2 AND status = 'grabbed'", sr.ID).Scan(&s2Grabbed)
	if s1Grabbed != 4 {
		t.Fatalf("expected all 4 Season 1 episodes marked grabbed via pack, got %d", s1Grabbed)
	}
	if s2Grabbed != 0 {
		t.Fatalf("expected 0 unannounced Season 2 episodes grabbed, got %d", s2Grabbed)
	}
	if n := queuedDownloads(t, dbm); n != 2 {
		t.Fatalf("expected exactly 2 downloads pushed (1 movie + 1 season pack), got %d", n)
	}
}

func TestHuntTitleTVFallsBackToEpisodesWhenNoSeasonPackExists(t *testing.T) {
	fs := &fakeSearcher{
		results: []indexers.SearchResult{
			{IndexerID: 1, IndexerName: "NzbIdx", Protocol: "newznab", Title: "Fallout.S01E01.1080p.WEB-DL.H265.HEVC-NZB", SizeGB: 1.9, Link: nzbLink("nzb.local/dl/ep1")},
			{IndexerID: 1, IndexerName: "NzbIdx", Protocol: "newznab", Title: "Fallout.S01E02.1080p.WEB-DL.H265.HEVC-NZB", SizeGB: 2.0, Link: nzbLink("nzb.local/dl/ep2")},
		},
	}
	dbm, _, tvSvc, dl, h := newTestEnv(t, fs)
	ctx := context.Background()

	addHeldProvider(t, dl, "Provider")

	sr, err := tvSvc.AddSeries(ctx, tv.AddSeriesInput{
		Title:   "Fallout",
		Year:    2024,
		Seasons: []tv.SeasonSpec{{SeasonNumber: 1, EpisodeCount: 2}},
	})
	if err != nil {
		t.Fatal(err)
	}
	aired := time.Now().UTC().AddDate(0, 0, -20).Format("2006-01-02")
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE episodes SET air_date = ? WHERE title_id = ?", aired, sr.ID)
		return err
	})

	rep, err := h.HuntTitle(ctx, "tv", sr.ID, AutoHuntOptions{Source: "request_hunt"})
	if err != nil {
		t.Fatalf("HuntTitle tv fallback: %v", err)
	}
	if rep.Grabbed != 2 {
		t.Fatalf("expected 2 episodes grabbed via fallback, got %+v", rep)
	}
}
