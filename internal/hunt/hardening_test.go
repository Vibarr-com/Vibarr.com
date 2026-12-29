package hunt

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/decision"
	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/tv"
)

func TestHuntTitleSeasonPackSucceedsWhenEpisodeOneAlreadyAvailable(t *testing.T) {
	fs := &fakeSearcher{
		results: []indexers.SearchResult{
			{
				IndexerID:   1,
				IndexerName: "NzbIdx",
				Protocol:    "newznab",
				Title:       "Severance.S01.1080p.WEB-DL.H265.HEVC-PACK",
				SizeGB:      10.5,
				Link:        nzbLink("nzb.local/dl/sev-s01-pack"),
			},
		},
	}
	dbm, _, tvSvc, dl, h := newTestEnv(t, fs)
	ctx := context.Background()
	addHeldProvider(t, dl, "Provider")

	sr, err := tvSvc.AddSeries(ctx, tv.AddSeriesInput{
		Title:   "Severance",
		Year:    2022,
		Seasons: []tv.SeasonSpec{{SeasonNumber: 1, EpisodeCount: 4}},
	})
	if err != nil {
		t.Fatal(err)
	}
	aired := time.Now().UTC().AddDate(0, 0, -60).Format("2006-01-02")
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE episodes SET air_date = ? WHERE title_id = ?", aired, sr.ID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "UPDATE episodes SET status = 'available', file_path = 'Severance/S01E01.mkv' WHERE title_id = ? AND season_number = 1 AND episode_number = 1", sr.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	rep, err := h.HuntTitle(ctx, "tv", sr.ID, AutoHuntOptions{Source: "request_hunt"})
	if err != nil {
		t.Fatalf("HuntTitle tv: %v", err)
	}
	if rep.Grabbed != 1 || rep.Failed != 0 {
		t.Fatalf("expected 1 season pack grabbed and 0 failed when E01 is already available, got %+v", rep)
	}
	var availCount, grabbedCount int
	_ = dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM episodes WHERE title_id = ? AND status = 'available'", sr.ID).Scan(&availCount)
	_ = dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM episodes WHERE title_id = ? AND status = 'grabbed'", sr.ID).Scan(&grabbedCount)
	if availCount != 1 || grabbedCount != 3 {
		t.Fatalf("expected 1 available (E01) and 3 grabbed (E02-E04), got available=%d grabbed=%d", availCount, grabbedCount)
	}
}

func TestHuntTitleCapsSeasonPackSearchesToMaxItems(t *testing.T) {
	fs := &fakeSearcher{results: nil}
	dbm, _, tvSvc, dl, h := newTestEnv(t, fs)
	ctx := context.Background()
	addHeldProvider(t, dl, "Provider")

	seasons := make([]tv.SeasonSpec, 0, 6)
	for s := 1; s <= 6; s++ {
		seasons = append(seasons, tv.SeasonSpec{SeasonNumber: s, EpisodeCount: 3})
	}
	sr, err := tvSvc.AddSeries(ctx, tv.AddSeriesInput{
		Title:   "LongRunner",
		Year:    2018,
		Seasons: seasons,
	})
	if err != nil {
		t.Fatal(err)
	}
	aired := time.Now().UTC().AddDate(0, 0, -90).Format("2006-01-02")
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE episodes SET air_date = ? WHERE title_id = ?", aired, sr.ID)
		return err
	})

	rep, err := h.HuntTitle(ctx, "tv", sr.ID, AutoHuntOptions{Source: "request_hunt", MaxItems: 2, DryRun: true})
	if err != nil {
		t.Fatalf("HuntTitle: %v", err)
	}
	if rep.Searched > 2 {
		t.Fatalf("expected HuntTitle to cap total searches (including season packs) at MaxItems=2, got %d", rep.Searched)
	}
}

func TestHuntTitleRecordsSeasonSearchFailure(t *testing.T) {
	fs := &fakeSearcher{}
	dbm, _, tvSvc, dl, h := newTestEnv(t, fs)
	ctx := context.Background()
	addHeldProvider(t, dl, "Provider")

	sr, err := tvSvc.AddSeries(ctx, tv.AddSeriesInput{
		Title:   "BrokenShow",
		Year:    2023,
		Seasons: []tv.SeasonSpec{{SeasonNumber: 1, EpisodeCount: 3}},
	})
	if err != nil {
		t.Fatal(err)
	}
	aired := time.Now().UTC().AddDate(0, 0, -30).Format("2006-01-02")
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE episodes SET air_date = ? WHERE title_id = ?", aired, sr.ID)
		return err
	})

	// Pass the initial HuntTitle checkIndexers call, then fail inside SearchSeason.
	h.idx = &flippingHealthySearcher{inner: fs, okCalls: 1}

	rep, err := h.HuntTitle(ctx, "tv", sr.ID, AutoHuntOptions{Source: "request_hunt", DryRun: true, MaxItems: 2})
	if err != nil {
		t.Fatalf("HuntTitle: %v", err)
	}
	if rep.Failed < 1 {
		t.Fatalf("expected season search failure to increment rep.Failed, got %+v", rep)
	}
	foundSeasonErr := false
	for _, it := range rep.Items {
		if it.Outcome == "error" && it.Display == "BrokenShow S01" {
			foundSeasonErr = true
			break
		}
	}
	if !foundSeasonErr {
		t.Fatalf("expected failed season search item in report, got %+v", rep.Items)
	}
}

type flippingHealthySearcher struct {
	inner   *fakeSearcher
	okCalls int
	calls   int
}

func (f *flippingHealthySearcher) EnabledCount(_ context.Context) (int, int, error) {
	f.calls++
	if f.calls <= f.okCalls {
		return 1, 1, nil
	}
	return 0, 0, nil
}

func (f *flippingHealthySearcher) SearchAllCats(ctx context.Context, q string, cats []int, profileID string) ([]indexers.SearchResult, []decision.DecisionVerdict, error) {
	return f.inner.SearchAllCats(ctx, q, cats, profileID)
}
