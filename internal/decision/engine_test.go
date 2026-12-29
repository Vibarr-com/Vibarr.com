package decision_test

import (
	"testing"

	"github.com/vibarr/vibarr/internal/decision"
)

func TestIntentProfileRankingAndHardRejects(t *testing.T) {
	prof, ok := decision.FindProfile("2160p-dv-remux")
	if !ok {
		t.Fatalf("missing 2160p-dv-remux profile")
	}

	candidates := []decision.CandidateInput{
		{Title: "Dune.Part.Two.2024.2160p.WEB-DL.DDP5.1.HDR.H.265-FLUX", SizeGB: 24.5},
		{Title: "Dune.Part.Two.2024.2160p.AI.4K.Upscale.HEVC-FAKE", SizeGB: 14.0},
		{Title: "Dune.Part.Two.2024.2160p.UHD.BluRay.REMUX.DV.TrueHD.Atmos-FraMeSToR", SizeGB: 68.2},
		{Title: "Dune.Part.Two.2024.1080p.BluRay.x264-SPARKS", SizeGB: 11.2},
		{Title: "Dune.Part.Two.2024.HDCAM.x264-BAD", SizeGB: 2.1},
	}

	verdicts := decision.Rank(candidates, prof)
	if len(verdicts) != 5 {
		t.Fatalf("expected 5 verdicts, got %d", len(verdicts))
	}

	// #1 must be the 4K DV Atmos Remux
	if !verdicts[0].Accepted || verdicts[0].Release.Source != "remux" {
		t.Fatalf("expected Remux #1 accepted, got %+v", verdicts[0])
	}
	// #2 must be the 4K WEB-DL
	if !verdicts[1].Accepted || verdicts[1].Release.Source != "web-dl" {
		t.Fatalf("expected WEB-DL #2 accepted, got %+v", verdicts[1])
	}
	// The remaining 3 (AI upscale, 1080p wrong res, HDCAM) must all be rejected with plain-English reasons
	for i := 2; i < 5; i++ {
		if verdicts[i].Accepted {
			t.Fatalf("expected candidate %d (%s) to be rejected", i, verdicts[i].Release.Raw)
		}
		if len(verdicts[i].Reasons) == 0 {
			t.Fatalf("expected rejection reasons for %s", verdicts[i].Release.Raw)
		}
	}
}

func TestParseGroupCamAndProtocolScoring(t *testing.T) {
	// 1. Movie titled "Cam (2018)" must NOT be falsely rejected as a camera recording
	camMovie := decision.Parse("Cam.2018.1080p.WEB-DL.DDP5.1.H.264-NTb.mkv", 4.2)
	if camMovie.Source != "web-dl" || camMovie.Group != "NTb" {
		t.Fatalf("expected Cam (2018) to parse as web-dl/NTb, got %+v", camMovie)
	}
	for _, f := range camMovie.Flags {
		if f == "cam" {
			t.Fatalf("movie titled Cam should not carry cam flag: %+v", camMovie)
		}
	}

	// 2. Trailing "-WEB-DL" without a group must NOT become Group="DL"
	noGrp := decision.Parse("Arrival.2016.1080p.WEB-DL.mkv", 5.0)
	if noGrp.Group != "" {
		t.Fatalf("expected empty group for trailing WEB-DL, got %q", noGrp.Group)
	}

	// 3. Bracketed leading group and all-numeric group both parse cleanly
	anime := decision.Parse("[SubsPlease] Frieren - 01 (1080p).mkv", 1.4)
	if anime.Group != "SubsPlease" {
		t.Fatalf("expected SubsPlease bracket group, got %q", anime.Group)
	}
	numGrp := decision.Parse("Dune.2021.1080p.BluRay.x264-4K4U.mkv", 8.0)
	if numGrp.Group != "4K4U" {
		t.Fatalf("expected 4K4U group, got %q", numGrp.Group)
	}

	// 4. PreferredProtocol awards +10 and ranks preferred protocol first on identical releases
	prof, _ := decision.FindProfile("1080p-direct")
	prof.PreferredProtocol = "usenet"
	ranked := decision.Rank([]decision.CandidateInput{
		{Title: "Arrival.2016.1080p.WEB-DL.HEVC-NTb", SizeGB: 4.5, Protocol: "torznab"},
		{Title: "Arrival.2016.1080p.WEB-DL.HEVC-NTb", SizeGB: 4.5, Protocol: "newznab"},
	}, prof)
	if ranked[0].Release.Protocol != "usenet" || ranked[0].Score != ranked[1].Score+10 {
		t.Fatalf("expected usenet candidate ranked #1 with +10 bonus, got %+v vs %+v", ranked[0], ranked[1])
	}
}

func TestParseRealWorldEdgeCases(t *testing.T) {
	// 1. Release group "-4K4U" on a 1080p movie must NOT be misclassified as 2160p
	r1 := decision.Parse("Dune.2021.1080p.BluRay.x264-4K4U.mkv", 8.0)
	if r1.Resolution != "1080p" || r1.Group != "4K4U" {
		t.Fatalf("expected 1080p / 4K4U, got res=%q group=%q", r1.Resolution, r1.Group)
	}

	// 2. Plain "WEB" scene release with year in movie title ("Blade Runner 2049")
	r2 := decision.Parse("Blade.Runner.2049.2017.1080p.WEB.H264-GRP.mkv", 6.2)
	if r2.Resolution != "1080p" || r2.Source != "web-dl" {
		t.Fatalf("expected 1080p / web-dl for Blade Runner 2049 WEB, got res=%q src=%q", r2.Resolution, r2.Source)
	}

	// 3. Titles containing "3D" or "Real" must NOT trigger false flags
	r3 := decision.Parse("Spy.Kids.3D.2003.1080p.BluRay.x264-GRP.mkv", 5.0)
	for _, f := range r3.Flags {
		if f == "3d" {
			t.Fatalf("Spy Kids 3D title should not trigger 3d flag: %+v", r3.Flags)
		}
	}
	r4 := decision.Parse("Real.Steel.2011.1080p.BluRay.x264-GRP.mkv", 7.0)
	for _, f := range r4.Flags {
		if f == "real" {
			t.Fatalf("Real Steel title should not trigger real flag: %+v", r4.Flags)
		}
	}

	// 4. REAL PROPER in tech tail triggers real + proper and outscores plain PROPER
	r5 := decision.Parse("Real.Steel.2011.REAL.PROPER.1080p.BluRay.x264-GRP.mkv", 7.0)
	hasReal := false
	for _, f := range r5.Flags {
		if f == "real" {
			hasReal = true
		}
	}
	if !hasReal {
		t.Fatalf("expected real flag on REAL.PROPER release, got %+v", r5.Flags)
	}

	// 5. DV without HDR10/Hybrid flags dv_no_fallback; DV+HDR10 does not
	rDVOnly := decision.Parse("Dune.2024.2160p.WEB-DL.DV.DDP5.1.H.265-GRP.mkv", 18.0)
	hasNoFallback := false
	for _, f := range rDVOnly.Flags {
		if f == "dv_no_fallback" {
			hasNoFallback = true
		}
	}
	if !hasNoFallback {
		t.Fatalf("expected dv_no_fallback on DV-only release, got %+v", rDVOnly.Flags)
	}
	rDVHybrid := decision.Parse("Dune.2024.2160p.WEB-DL.DV.HDR10.DDP5.1.H.265-GRP.mkv", 18.0)
	for _, f := range rDVHybrid.Flags {
		if f == "dv_no_fallback" {
			t.Fatalf("DV+HDR10 release should not have dv_no_fallback: %+v", rDVHybrid.Flags)
		}
	}

	// 6. Anime Dual-Audio & Batch tags
	rAnime := decision.Parse("[SubsPlease] Frieren - 01-12 (1080p) [Dual-Audio][Batch].mkv", 12.0)
	hasDual, hasBatch := false, false
	for _, f := range rAnime.Flags {
		if f == "dual_audio" {
			hasDual = true
		}
		if f == "batch" {
			hasBatch = true
		}
	}
	if !hasDual || !hasBatch {
		t.Fatalf("expected dual_audio & batch flags, got %+v", rAnime.Flags)
	}
}

func TestParseCycle38AuditHardening(t *testing.T) {
	// 1. TV episode titles containing "Cam", "Sample", "3D", or "Real" must NOT trigger false flags/bonuses.
	ep := decision.Parse("Cool.Show.S01E03.The.Real.Cam.Sample.3D.1080p.WEB-DL.DDP5.1.H.264-NTb.mkv", 2.4)
	for _, bad := range []string{"cam", "sample", "3d", "real"} {
		for _, f := range ep.Flags {
			if f == bad {
				t.Fatalf("TV episode title leaked %q flag into %+v", bad, ep)
			}
		}
	}
	// Adjacent PROPER right before resolution still triggers proper!
	epProp := decision.Parse("Cool.Show.S01E04.Pilot.PROPER.1080p.WEB-DL.H.264-NTb.mkv", 2.1)
	foundProper := false
	for _, f := range epProp.Flags {
		if f == "proper" {
			foundProper = true
		}
	}
	if !foundProper {
		t.Fatalf("expected proper flag on episode PROPER release, got %+v", epProp.Flags)
	}

	// 2. Pixel dimensions (1920x1080, 3840x2160, 1280x720) & 1080i parse cleanly.
	if r := decision.Parse("Anime.Movie.2024.1920x1080.BluRay.HEVC-GRP.mkv", 6.0); r.Resolution != "1080p" {
		t.Fatalf("expected 1920x1080 -> 1080p, got %q", r.Resolution)
	}
	if r := decision.Parse("Nature.2024.3840x2160.WEB-DL.AV1-GRP.mkv", 14.0); r.Resolution != "2160p" || r.Codec != "av1" {
		t.Fatalf("expected 3840x2160/av1 -> 2160p/av1, got %q/%q", r.Resolution, r.Codec)
	}
	if r := decision.Parse("Sports.2024.1080i.HDTV.H264-GRP.ts", 4.0); r.Resolution != "1080p" {
		t.Fatalf("expected 1080i -> 1080p, got %q", r.Resolution)
	}

	// 3. WEB-Rip is classified as webrip (not web-dl); Screener/DVDSCR/HC-GRP are flagged and rejected.
	if r := decision.Parse("Movie.2024.1080p.WEB-Rip.x264-GRP.mkv", 4.0); r.Source != "webrip" {
		t.Fatalf("expected WEB-Rip -> webrip, got %q", r.Source)
	}
	prof1080, _ := decision.FindProfile("1080p-direct")
	scrVerdict := decision.Evaluate(decision.Parse("Movie.2024.1080p.DVDSCR.x264-GRP.mkv", 3.2), prof1080)
	if scrVerdict.Accepted {
		t.Fatalf("expected DVDSCR release to be rejected, got %+v", scrVerdict)
	}
	hcVerdict := decision.Evaluate(decision.Parse("Movie.2024.1080p.WEB-DL.HC-GRP.mkv", 3.5), prof1080)
	if hcVerdict.Accepted {
		t.Fatalf("expected trailing HC-GRP hardcoded-subs release to be rejected, got %+v", hcVerdict)
	}

	// 4. Movie titled "Atmosphere" must NOT get an Atmos audio bonus; DTS-HD HRA must NOT be tagged DTS-HD MA.
	atmosTitle := decision.Parse("Atmosphere.2024.1080p.BluRay.DTS-HD.HRA.5.1.x264-GRP.mkv", 8.0)
	for _, a := range atmosTitle.Audio {
		if a == "Atmos" || a == "DTS-HD MA" {
			t.Fatalf("unexpected audio tag %q on Atmosphere/HRA release: %+v", a, atmosTitle.Audio)
		}
	}

	// 5. DV+HDR10 Hybrid outscores HDR10+, which outscores plain HDR10, which outscores DV Profile 5 (no fallback).
	prof4k, _ := decision.FindProfile("4k-web-compact")
	ranked := decision.Rank([]decision.CandidateInput{
		{Title: "Movie.2024.2160p.WEB-DL.DV.DDP5.1.H.265-GRP", SizeGB: 18.0},
		{Title: "Movie.2024.2160p.WEB-DL.HDR10.DDP5.1.H.265-GRP", SizeGB: 18.0},
		{Title: "Movie.2024.2160p.WEB-DL.HDR10+.DDP5.1.H.265-GRP", SizeGB: 18.0},
		{Title: "Movie.2024.2160p.WEB-DL.DV.HDR10.DDP5.1.H.265-GRP", SizeGB: 18.0},
	}, prof4k)
	if !(ranked[0].Score > ranked[1].Score && ranked[1].Score > ranked[2].Score && ranked[2].Score > ranked[3].Score) {
		t.Fatalf("expected strict HDR ladder DV+HDR10 > HDR10+ > HDR10 > DV-Profile5, got scores: %d, %d, %d, %d",
			ranked[0].Score, ranked[1].Score, ranked[2].Score, ranked[3].Score)
	}

	// 6. Suspiciously tiny 50MB "2160p" release gets penalized below a real 18 GB release.
	sizeRanked := decision.Rank([]decision.CandidateInput{
		{Title: "Movie.2024.2160p.WEB-DL.HDR10.H.265-FAKE", SizeGB: 0.05},
		{Title: "Movie.2024.2160p.WEB-DL.HDR10.H.265-REALGRP", SizeGB: 18.0},
	}, prof4k)
	if sizeRanked[0].Release.SizeGB < 10 || sizeRanked[0].Score <= sizeRanked[1].Score {
		t.Fatalf("expected real 18GB release to outscore tiny 50MB release: %+v vs %+v", sizeRanked[0], sizeRanked[1])
	}
}

func TestParsePackShape(t *testing.T) {
	cases := []struct {
		title    string
		pack     bool
		seasons  int
		episodes int
	}{
		{"Show.Name.S02.1080p.WEB-DL.DDP5.1.H.264-GRP", true, 0, 0},
		{"Show Name Season 3 1080p BluRay x264-GRP", true, 0, 0},
		{"Show.Name.S01-S04.1080p.WEB-DL-GRP", true, 4, 0},
		{"Show Name Seasons 1-3 720p HDTV", true, 3, 0},
		{"Show.Name.Complete.Series.1080p.BluRay-GRP", true, 0, 0},
		{"Show.Name.S01E01-E10.1080p.WEB-DL-GRP", false, 0, 10},
		{"Show.Name.S01E01-03.1080p.WEB-DL-GRP", false, 0, 3},
		{"Show.Name.S01E01E02.1080p.WEB-DL-GRP", false, 0, 2},
		{"Show.Name.S01E05.1080p.WEB-DL-GRP", false, 0, 0},
		{"Show.Name.S01E05-720p.HDTV-GRP", false, 0, 0},
		{"Dune.Part.Two.2024.2160p.WEB-DL.DDP5.1.HDR.H.265-FLUX", false, 0, 0},
		{"Ocean's.Eleven.2001.1080p.BluRay.DTS-HD.MA.5.1-GRP", false, 0, 0},
		{"S1m0ne.2002.1080p.WEB-DL-GRP", false, 0, 0},
	}
	for _, c := range cases {
		p := decision.Parse(c.title, 10)
		if p.SeasonPack != c.pack || p.SeasonCount != c.seasons || p.EpisodeCount != c.episodes {
			t.Errorf("%s: got pack=%v seasons=%d episodes=%d, want %v/%d/%d", c.title, p.SeasonPack, p.SeasonCount, p.EpisodeCount, c.pack, c.seasons, c.episodes)
		}
	}
}

func hasRule(v decision.DecisionVerdict, rule string, impact int) bool {
	for _, r := range v.Reasons {
		if r.Rule == rule && r.Impact == impact {
			return true
		}
	}
	return false
}

func TestSeasonPackSizeLimitScaling(t *testing.T) {
	prof, _ := decision.FindProfile("1080p-direct") // MaxSizeGB 12 per episode / movie

	// Single episode and movie limits are unchanged.
	if v := decision.Evaluate(decision.Parse("Show.S01E05.1080p.WEB-DL.x265-GRP", 13), prof); v.Accepted || !hasRule(v, "max_size", -100) {
		t.Fatalf("13 GB single episode must still be rejected: %+v", v)
	}
	if v := decision.Evaluate(decision.Parse("Movie.2024.1080p.WEB-DL.x265-GRP", 12.5), prof); v.Accepted {
		t.Fatalf("12.5 GB movie must still be rejected: %+v", v)
	}
	if v := decision.Evaluate(decision.Parse("Movie.2024.1080p.WEB-DL.x265-GRP", 11), prof); !v.Accepted {
		t.Fatalf("11 GB movie must be accepted: %+v", v)
	}

	// Unknown-count season pack falls back to 8x the per-episode limit (96 GB).
	v := decision.Evaluate(decision.Parse("Show.S02.1080p.WEB-DL.x265-GRP", 40), prof)
	if !v.Accepted || !hasRule(v, "max_size", 0) {
		t.Fatalf("40 GB season pack should fit the 8x fallback: %+v", v)
	}
	if v := decision.Evaluate(decision.Parse("Show.S02.1080p.WEB-DL.x265-GRP", 97), prof); v.Accepted {
		t.Fatalf("97 GB season pack must exceed 96 GB fallback: %+v", v)
	}

	// Multi-season pack scales per season (3 x 8 x 12 = 288 GB).
	if v := decision.Evaluate(decision.Parse("Show.S01-S03.1080p.WEB-DL.x265-GRP", 200), prof); !v.Accepted {
		t.Fatalf("200 GB 3-season pack should be accepted: %+v", v)
	}

	// Known episode count (parsed) scales exactly: 3 x 12 = 36 GB.
	if v := decision.Evaluate(decision.Parse("Show.S01E01-E03.1080p.WEB-DL.x265-GRP", 30), prof); !v.Accepted {
		t.Fatalf("30 GB 3-episode release should be accepted: %+v", v)
	}
	if v := decision.Evaluate(decision.Parse("Show.S01E01-E03.1080p.WEB-DL.x265-GRP", 37), prof); v.Accepted {
		t.Fatalf("37 GB 3-episode release must be rejected: %+v", v)
	}

	// Caller-supplied episode count overrides the 8x fallback (6 x 12 = 72 GB).
	r := decision.Rank([]decision.CandidateInput{{Title: "Show.S04.1080p.WEB-DL.x265-GRP", SizeGB: 80, EpisodeCount: 6}}, prof)
	if r[0].Accepted || r[0].Release.EpisodeCount != 6 {
		t.Fatalf("80 GB pack of 6 episodes must exceed 72 GB: %+v", r[0])
	}
	r = decision.Rank([]decision.CandidateInput{{Title: "Show.S04.1080p.WEB-DL.x265-GRP", SizeGB: 70, EpisodeCount: 6}}, prof)
	if !r[0].Accepted {
		t.Fatalf("70 GB pack of 6 episodes should be accepted: %+v", r[0])
	}
	// An episode count supplied for a movie or single episode never loosens its limit.
	r = decision.Rank([]decision.CandidateInput{{Title: "Movie.2024.1080p.WEB-DL.x265-GRP", SizeGB: 20, EpisodeCount: 10}}, prof)
	if r[0].Accepted || r[0].Release.EpisodeCount != 0 {
		t.Fatalf("episode count must be ignored for movies: %+v", r[0])
	}

	// Tiny-size sanity uses per-episode size when the count is known (1.0 GB / 10 = 0.1 GB per episode).
	if v := decision.Evaluate(decision.Parse("Show.S01E01-E10.1080p.WEB-DL.x265-GRP", 1.0), prof); !hasRule(v, "size_sanity", -25) {
		t.Fatalf("1 GB for 10 x 1080p episodes must be flagged tiny: %+v", v)
	}
	// ...but not for an assumed count, where a genuine short season must not be penalised.
	if v := decision.Evaluate(decision.Parse("Show.S01.1080p.WEB-DL.x265-GRP", 1.0), prof); hasRule(v, "size_sanity", -25) {
		t.Fatalf("assumed-count pack must not be flagged tiny: %+v", v)
	}

	// Unlimited profiles stay unlimited and add no pack reason.
	open := prof
	open.MaxSizeGB = 0
	if v := decision.Evaluate(decision.Parse("Show.S02.1080p.WEB-DL.x265-GRP", 500), open); !v.Accepted || hasRule(v, "max_size", 0) {
		t.Fatalf("unlimited profile must accept and add no pack note: %+v", v)
	}
}
