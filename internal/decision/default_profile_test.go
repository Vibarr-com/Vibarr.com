package decision_test

import (
	"context"
	"testing"

	"github.com/vibarr/vibarr/internal/decision"
)

func TestDefaultNoProfileAcceptsAnyCleanResolutionAndSize(t *testing.T) {
	prof, ok := decision.FindProfile(decision.DefaultProfileID)
	if !ok {
		t.Fatalf("DefaultProfileID %q not found in BuiltinProfiles", decision.DefaultProfileID)
	}
	if prof.ID != "any" || len(prof.AllowedRes) != 0 || prof.MaxSizeGB != 0 {
		t.Fatalf("unexpected default profile config: %+v", prof)
	}

	// Clean releases across every resolution (including unlabeled) and large file sizes must be accepted.
	clean := []decision.CandidateInput{
		{Title: "Arrival.2016.2160p.UHD.BluRay.REMUX.HEVC.TrueHD.Atmos-GRP", SizeGB: 78},
		{Title: "Arrival.2016.1080p.WEB-DL.DDP5.1.H.264-GRP", SizeGB: 14},
		{Title: "Arrival.2016.720p.BluRay.x264-GRP", SizeGB: 4.5},
		{Title: "Arrival.2016.480p.WEBRip.x264-GRP", SizeGB: 1.2},
		{Title: "Arrival.2016.WEB-DL.x264-GRP", SizeGB: 3.0},
	}
	ranked := decision.Rank(clean, prof)
	for _, v := range ranked {
		if !v.Accepted {
			t.Errorf("default profile %q should accept %q, got rejected: %+v", prof.ID, v.Release.Raw, v.Reasons)
		}
	}
	// Higher clean resolutions must naturally rank above lower ones.
	scoreByRes := map[string]int{}
	for _, v := range ranked {
		scoreByRes[v.Release.Resolution] = v.Score
	}
	if !(scoreByRes["1080p"] > scoreByRes["720p"] && scoreByRes["720p"] > scoreByRes["480p"]) {
		t.Fatalf("expected 1080p > 720p > 480p under default profile, got %v", scoreByRes)
	}

	// Junk releases must still be hard-rejected even under No Profile.
	for _, bad := range []string{
		"Arrival.2016.1080p.HDCAM.x264-GRP",
		"Arrival.2016.TS.x264-GRP",
		"Arrival.2016.1080p.DVDSCR.x264-GRP",
		"Arrival.2016.1080p.WEB-DL.Sample-GRP",
		"Arrival.2016.2160p.COMPLETE.UHD.BLURAY-GRP",
	} {
		v := decision.Evaluate(decision.Parse(bad, 4), prof)
		if v.Accepted {
			t.Errorf("default profile should still reject junk %q", bad)
		}
	}
}

func TestCustomProfileWithoutAllowedResRanksWithoutLockingOut(t *testing.T) {
	ctx := context.Background()
	dbm := openTestDB(t)
	st := decision.NewStore(dbm)

	created, err := st.Create(ctx, decision.IntentProfile{
		ID:               "prefer-1080p-no-lock",
		Name:             "Prefer 1080p (No Lockout)",
		Description:      "Boosts 1080p releases without rejecting 4K or 720p",
		PreferredRes:     "1080p",
		AllowedRes:       []string{},
		PreferredSources: []string{"web-dl", "bluray"},
		MaxSizeGB:        0,
		HardRejectFlags:  []string{"cam", "ts", "sample"},
	})
	if err != nil {
		t.Fatalf("Create non-lockout profile: %v", err)
	}
	if len(created.AllowedRes) != 0 || created.PreferredRes != "1080p" {
		t.Fatalf("unexpected validated profile: %+v", created)
	}

	ranked := decision.Rank([]decision.CandidateInput{
		{Title: "Movie.2024.2160p.WEB-DL.HEVC-GRP", SizeGB: 18},
		{Title: "Movie.2024.1080p.WEB-DL.x264-GRP", SizeGB: 6},
		{Title: "Movie.2024.720p.WEB-DL.x264-GRP", SizeGB: 2.5},
	}, created)
	for _, v := range ranked {
		if !v.Accepted {
			t.Fatalf("non-lockout profile rejected %q: %+v", v.Release.Raw, v.Reasons)
		}
	}
	if ranked[0].Release.Resolution != "1080p" {
		t.Fatalf("expected preferred resolution 1080p ranked #1, got %s (%+v)", ranked[0].Release.Resolution, ranked)
	}
}
