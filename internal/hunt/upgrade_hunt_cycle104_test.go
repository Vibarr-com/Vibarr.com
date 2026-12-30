package hunt

import (
	"context"
	"testing"

	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/movies"
)

func TestAutoHuntUpgradeHuntingAndLoopProtection(t *testing.T) {
	fs := &fakeSearcher{}
	dbm, movSvc, _, dlSvc, h := newTestEnv(t, fs)
	ctx := context.Background()

	addHeldProvider(t, dlSvc, "Provider")

	// Movie 1: already met cutoff (1080p WEB-DL in 1080p-direct profile) -> must NOT be upgrade-hunted!
	mMet, err := movSvc.AddMovie(ctx, movies.AddMovieInput{
		Title: "Cutoff Met", Year: 2022,
		Slots: []movies.SlotInput{{Label: "1080p", Profile: "1080p-direct", Edition: "Standard"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = dbm.Main.ExecContext(ctx,
		`UPDATE slots SET status = 'available', file_path = 'Movies/Cutoff Met (2022)/Cutoff Met (2022).mkv', file_size_bytes = 5000000000, measured_quality = '{"resolution":"1080p","source":"web-dl","codec":"hevc"}' WHERE id = ?`,
		mMet.Slots[0].ID,
	)

	// Movie 2: below cutoff (720p WEBRip in 1080p-direct profile) -> eligible for upgrade!
	mLow, err := movSvc.AddMovie(ctx, movies.AddMovieInput{
		Title: "Needs Upgrade", Year: 2023,
		Slots: []movies.SlotInput{{Label: "1080p", Profile: "1080p-direct", Edition: "Standard"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = dbm.Main.ExecContext(ctx,
		`UPDATE slots SET status = 'available', file_path = 'Movies/Needs Upgrade (2023)/Needs Upgrade (2023).mkv', file_size_bytes = 1500000000, measured_quality = '{"resolution":"720p","source":"webrip","codec":"h264"}' WHERE id = ?`,
		mLow.Slots[0].ID,
	)

	// 1. Default IncludeUpgrades=false skips available movies completely.
	repOff, err := h.AutoHunt(ctx, AutoHuntOptions{DryRun: false, MaxItems: 5, IncludeUpgrades: false})
	if err != nil || !repOff.Skipped {
		t.Fatalf("expected skip when IncludeUpgrades=false and no missing targets, got rep=%+v err=%v", repOff, err)
	}

	// 2. IncludeUpgrades=true with ONLY a same-tier 720p WEBRip candidate -> refuses sidegrade (no upgrade loop!).
	fs.results = []indexers.SearchResult{
		{IndexerID: 1, IndexerName: "NzbIdx", Protocol: "newznab", Title: "Needs.Upgrade.2023.720p.WEBRip.x264-SAME", SizeGB: 1.5, Link: nzbLink("nzb.local/dl/same.nzb")},
	}
	repSame, err := h.AutoHunt(ctx, AutoHuntOptions{DryRun: false, MaxItems: 5, IncludeUpgrades: true})
	if err != nil || repSame.Searched != 1 || repSame.Grabbed != 0 || repSame.Items[0].Outcome != "no_upgrade" {
		t.Fatalf("expected sidegrade refused (no_upgrade) and cutoff-met skipped, got rep=%+v err=%v", repSame, err)
	}

	// 3. IncludeUpgrades=true with a genuine 1080p WEB-DL HEVC upgrade -> grabs upgrade cleanly!
	fs.results = []indexers.SearchResult{
		{IndexerID: 1, IndexerName: "NzbIdx", Protocol: "newznab", Title: "Needs.Upgrade.2023.1080p.WEB-DL.H265.HEVC-BETTER", SizeGB: 4.5, Link: nzbLink("nzb.local/dl/better.nzb")},
	}
	repUp, err := h.AutoHunt(ctx, AutoHuntOptions{DryRun: false, MaxItems: 5, IncludeUpgrades: true})
	if err != nil || repUp.Searched != 1 || repUp.Grabbed != 1 || repUp.Items[0].Outcome != "grabbed" {
		t.Fatalf("expected 1080p HEVC upgrade grabbed, got rep=%+v err=%v", repUp, err)
	}
}
