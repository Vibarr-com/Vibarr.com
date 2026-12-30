package hunt

import (
	"context"
	"testing"

	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/tv"
)

func TestTVSeriesProfileUsedBySearchAndUpgradeHunt(t *testing.T) {
	fs := &fakeSearcher{
		results: []indexers.SearchResult{
			{
				IndexerID:   1,
				IndexerName: "Geek",
				Protocol:    "newznab",
				Title:       "Severance.S01E01.1080p.BluRay.x264-GRP",
				SizeGB:      4.0,
				Link:        nzbLink("idx/1080"),
			},
			{
				IndexerID:   1,
				IndexerName: "Geek",
				Protocol:    "newznab",
				Title:       "Severance.S01E01.2160p.UHD.BluRay.REMUX.DV.HDR.Atmos.HEVC-GRP",
				SizeGB:      18.0,
				Link:        nzbLink("idx/2160"),
			},
		},
	}
	dbm, _, tvSvc, _, h := newTestEnv(t, fs)
	ctx := context.Background()

	sr, err := tvSvc.AddSeries(ctx, tv.AddSeriesInput{
		Title:   "Severance",
		Year:    2022,
		Profile: "2160p-dv-remux",
		Seasons: []tv.SeasonSpec{{SeasonNumber: 1, EpisodeCount: 1}},
	})
	if err != nil {
		t.Fatalf("AddSeries: %v", err)
	}

	// Empty profileID in SearchEpisode must adopt the series' saved 2160p-dv-remux profile.
	out, err := h.SearchEpisode(ctx, sr.ID, sr.Episodes[0].ID, "")
	if err != nil {
		t.Fatalf("SearchEpisode: %v", err)
	}
	if out.ProfileID != "2160p-dv-remux" {
		t.Fatalf("SearchEpisode profile = %q, want 2160p-dv-remux", out.ProfileID)
	}
	if len(out.Candidates) == 0 || out.Candidates[0].ReleaseTitle != "Severance.S01E01.2160p.UHD.BluRay.REMUX.DV.HDR.Atmos.HEVC-GRP" {
		t.Fatalf("expected 2160p release ranked first for 2160p-dv-remux TV series, got %+v", out.Candidates)
	}

	// Mark episode available at 1080p BluRay (already at 1080p-direct cutoff); upgrade hunt must still pick it for 2160p-dv-remux.
	if _, err := dbm.Main.ExecContext(ctx,
		`UPDATE episodes SET status = 'available', file_path = '/media/TV/Severance/Season 01/Severance.S01E01.1080p.BluRay.mkv', measured_quality = '{"resolution":"1080p","source":"bluray","codec":"h264"}' WHERE id = ?`,
		sr.Episodes[0].ID,
	); err != nil {
		t.Fatal(err)
	}
	targets, _, err := h.pickUpgradeTargets(ctx, 10, 0)
	if err != nil {
		t.Fatalf("pickUpgradeTargets: %v", err)
	}
	if len(targets) != 1 || targets[0].targetID != sr.Episodes[0].ID {
		t.Fatalf("expected 1080p episode of 4K TV series to be picked for upgrade, got %+v", targets)
	}
}
