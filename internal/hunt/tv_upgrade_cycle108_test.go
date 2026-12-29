package hunt

import (
	"context"
	"testing"

	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/tv"
)

func TestAutoHuntTVEpisodeUpgradeHuntingAndLoopProtection(t *testing.T) {
	fs := &fakeSearcher{}
	dbm, _, tvSvc, dlSvc, h := newTestEnv(t, fs)
	ctx := context.Background()

	addHeldProvider(t, dlSvc, "Provider")

	sr, err := tvSvc.AddSeries(ctx, tv.AddSeriesInput{
		Title: "Silo", Year: 2023, InitialSeasons: 1, EpsPerSeason: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	// E01: already met cutoff (1080p WEB-DL) -> must NOT be upgrade-hunted.
	_, _ = dbm.Main.ExecContext(ctx,
		`UPDATE episodes SET status = 'available', air_date = '2023-05-05', file_path = 'TV/Silo/Season 01/Silo - S01E01.mkv', file_size_bytes = 2500000000, measured_quality = '{"resolution":"1080p","source":"web-dl","codec":"hevc"}' WHERE id = ?`,
		sr.Episodes[0].ID,
	)
	// E02: below cutoff (720p WEBRip) -> eligible for upgrade.
	_, _ = dbm.Main.ExecContext(ctx,
		`UPDATE episodes SET status = 'available', air_date = '2023-05-05', file_path = 'TV/Silo/Season 01/Silo - S01E02.mkv', file_size_bytes = 900000000, measured_quality = '{"resolution":"720p","source":"webrip","codec":"h264"}' WHERE id = ?`,
		sr.Episodes[1].ID,
	)

	// 1. IncludeUpgrades=false skips available episodes cleanly.
	repOff, err := h.AutoHunt(ctx, AutoHuntOptions{DryRun: false, MaxItems: 5, IncludeUpgrades: false})
	if err != nil || !repOff.Skipped {
		t.Fatalf("expected skip when IncludeUpgrades=false, got rep=%+v err=%v", repOff, err)
	}

	// 2. IncludeUpgrades=true with only a same-tier 720p WEBRip -> refuses sidegrade (no upgrade loop!).
	fs.results = []indexers.SearchResult{
		{IndexerID: 1, IndexerName: "NzbIdx", Protocol: "newznab", Title: "Silo.S01E02.720p.WEBRip.x264-SAME", SizeGB: 0.9, Link: nzbLink("nzb.local/dl/silo-same.nzb")},
	}
	repSame, err := h.AutoHunt(ctx, AutoHuntOptions{DryRun: false, MaxItems: 5, IncludeUpgrades: true})
	if err != nil || repSame.Searched != 1 || repSame.Grabbed != 0 || repSame.Items[0].Outcome != "no_upgrade" || repSame.Items[0].TargetID != sr.Episodes[1].ID {
		t.Fatalf("expected S01E02 sidegrade refused and S01E01 skipped, got rep=%+v err=%v", repSame, err)
	}

	// 3. IncludeUpgrades=true with a genuine 1080p WEB-DL HEVC upgrade -> grabs cleanly!
	fs.results = []indexers.SearchResult{
		{IndexerID: 1, IndexerName: "NzbIdx", Protocol: "newznab", Title: "Silo.S01E02.1080p.WEB-DL.H265.HEVC-BETTER", SizeGB: 2.2, Link: nzbLink("nzb.local/dl/silo-up.nzb")},
	}
	repUp, err := h.AutoHunt(ctx, AutoHuntOptions{DryRun: false, MaxItems: 5, IncludeUpgrades: true})
	if err != nil || repUp.Searched != 1 || repUp.Grabbed != 1 || repUp.Items[0].Outcome != "grabbed" || repUp.Items[0].Kind != TargetEpisode {
		t.Fatalf("expected S01E02 1080p upgrade grabbed, got rep=%+v err=%v", repUp, err)
	}
}
