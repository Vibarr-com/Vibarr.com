package decision_test

import (
	"slices"
	"testing"

	"github.com/vibarr/vibarr/internal/decision"
)

func TestMPEGTSExtensionNotMisflaggedAsTelesync_Cycle115(t *testing.T) {
	prof, ok := decision.FindProfile("1080p-direct")
	if !ok {
		t.Fatal("missing 1080p-direct profile")
	}

	// Legitimate MPEG-TS broadcast capture must NOT be flagged "ts" (Telesync).
	tsCap := decision.Parse("Sports.2024.1080i.HDTV.H264-GRP.ts", 4.0)
	if slices.Contains(tsCap.Flags, "ts") {
		t.Fatalf("MPEG .ts container falsely flagged as Telesync: flags=%v", tsCap.Flags)
	}
	if v := decision.Evaluate(tsCap, prof); !v.Accepted {
		t.Fatalf("legitimate .ts broadcast falsely rejected: %+v", v)
	}

	// Genuine Telesync release in .mkv or .ts container MUST still be rejected.
	for _, fake := range []string{
		"Blockbuster.2026.1080p.TS.x264-BAD.mkv",
		"Blockbuster.2026.1080p.HDTS.x264-BAD.ts",
	} {
		v := decision.Evaluate(decision.Parse(fake, 2.0), prof)
		if v.Accepted || !slices.Contains(v.Release.Flags, "ts") {
			t.Fatalf("Telesync %q must be rejected with ts flag, got accepted=%v flags=%v", fake, v.Accepted, v.Release.Flags)
		}
	}
}

func TestChainedMultiEpFourDigitAndDailyShowTechTail_Cycle115(t *testing.T) {
	prof, _ := decision.FindProfile("1080p-direct")

	// Chained multi-episode on a year-titled show must skip episode title words before 1080p.
	chained := decision.Parse("Show.2020.S01E01E02.The.Real.Cam.Sample.1080p.WEB-DL.H264-NTb.mkv", 3.2)
	if chained.EpisodeCount != 2 {
		t.Fatalf("expected EpisodeCount=2 for S01E01E02, got %d", chained.EpisodeCount)
	}
	for _, bad := range []string{"cam", "sample", "real"} {
		if slices.Contains(chained.Flags, bad) {
			t.Fatalf("episode title leaked %q into chained multi-episode flags=%v", bad, chained.Flags)
		}
	}
	if v := decision.Evaluate(chained, prof); !v.Accepted {
		t.Fatalf("clean chained multi-episode rejected: %+v", v)
	}

	// 4-digit anime/long-running episode numbers (e.g. One Piece E1105+) must anchor techTail cleanly.
	longRun := decision.Parse("One.Piece.S21E1105.Real.Cam.1080p.WEB-DL.H264-GRP.mkv", 1.5)
	if slices.Contains(longRun.Flags, "cam") || slices.Contains(longRun.Flags, "real") {
		t.Fatalf("4-digit episode title leaked flags=%v", longRun.Flags)
	}
	longMulti := decision.Parse("One.Piece.S21E1105-E1108.1080p.WEB-DL.H264-GRP.mkv", 6.0)
	if longMulti.EpisodeCount != 4 {
		t.Fatalf("expected 4 episodes for S21E1105-E1108, got %d", longMulti.EpisodeCount)
	}

	// Daily show guest/segment title containing "Cam" or "Sample" must not falsely reject.
	daily := decision.Parse("Late.Show.2026.12.12.Cam.Sample.PROPER.1080p.WEB-DL.H264-NTb.mkv", 1.8)
	if slices.Contains(daily.Flags, "cam") || slices.Contains(daily.Flags, "sample") {
		t.Fatalf("daily show guest name leaked flags=%v", daily.Flags)
	}
	if !slices.Contains(daily.Flags, "proper") {
		t.Fatalf("expected adjacent PROPER on daily show to be retained, got flags=%v", daily.Flags)
	}
}

func TestReleaseGroupHyphenatedUsenetPostTagsAndNumeric_Cycle115(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{"Dune.2021.1080p.BluRay.x264-D-Z0N3.mkv", "D-Z0N3"},
		{"Dune.2021.1080p.BluRay.x265-YTS-MX.mp4", "YTS-MX"},
		{"Dune.2021.1080p.WEB-DL.H.264-NTb[eztv].mkv", "NTb"},
		{"Dune.2021.1080p.WEB-DL.H.264-NTb-Obfuscated.mkv", "NTb"},
		{"Dune.2021.1080p.BluRay.x264-SPARKS-xpost[rartv].mkv", "SPARKS"},
		{"Dune.2021.1080p.BluRay.x264-FLUX-NZBGeek.nzb", "FLUX"},
		{"Dune.2024.1080p.BluRay.x264-126811.mkv", "126811"},
		{"Dune.2024.1080p.WEB-DL.H-265.mkv", ""},
		{"Dune.2024.1080p.BluRay.x264-NoGrp.mkv", ""},
		{"Movie-2024.mkv", ""},
	}
	for _, c := range cases {
		got := decision.Parse(c.raw, 4.0).Group
		if got != c.want {
			t.Errorf("Parse(%q).Group = %q, want %q", c.raw, got, c.want)
		}
	}
}

func TestHDRAudioEditionAndRepack2Ranking_Cycle115(t *testing.T) {
	prof4k, _ := decision.FindProfile("2160p-dv-remux")

	// HLG broadcast HDR and HDR10P shorthand recognized cleanly.
	hlg := decision.Parse("Planet.Earth.III.S01E01.2160p.WEB-DL.HLG.H.265-NTb.mkv", 8.0)
	if !slices.Contains(hlg.HDR, "HLG") {
		t.Fatalf("expected HLG in HDR, got %v", hlg.HDR)
	}
	dvPlus := decision.Parse("Dune.2024.2160p.UHD.BluRay.REMUX.DV.HDR10P.DTS.HD.MA.5.1-FraMeSToR.mkv", 65.0)
	if !slices.Contains(dvPlus.HDR, "DV") || !slices.Contains(dvPlus.HDR, "HDR10+") {
		t.Fatalf("expected DV + HDR10+ from HDR10P, got %v", dvPlus.HDR)
	}
	if slices.Contains(dvPlus.Flags, "dv_no_fallback") {
		t.Fatalf("DV + HDR10P should not flag dv_no_fallback: %v", dvPlus.Flags)
	}
	// Dot-separated DTS.HD.MA must be detected as DTS-HD MA and get lossless audio bonus.
	if !slices.Contains(dvPlus.Audio, "DTS-HD MA") {
		t.Fatalf("expected DTS.HD.MA to parse as DTS-HD MA, got %v", dvPlus.Audio)
	}
	// Dot-separated DTS.HD.HRA must still be excluded.
	hra := decision.Parse("Movie.2024.1080p.BluRay.DTS.HD.HRA.5.1.x264-GRP.mkv", 8.0)
	if slices.Contains(hra.Audio, "DTS-HD MA") {
		t.Fatalf("DTS.HD.HRA must not parse as DTS-HD MA, got %v", hra.Audio)
	}

	// Dual-track Remux (TrueHD 7.1 + DDP 5.1) must keep DDP5.1 scoped instead of mislabeling DDP7.1.
	dual := decision.Parse("Dune.2024.2160p.BluRay.REMUX.TrueHD.7.1.Atmos.DDP5.1.FLAC-GRP.mkv", 62.0)
	if !slices.Contains(dual.Audio, "DDP5.1") || slices.Contains(dual.Audio, "DDP7.1") {
		t.Fatalf("expected DDP5.1 (not DDP7.1) on TrueHD 7.1 + DDP5.1 Remux, got %v", dual.Audio)
	}
	if !slices.Contains(dual.Audio, "FLAC") {
		t.Fatalf("expected FLAC in audio tags, got %v", dual.Audio)
	}

	// DV+HDR10+ outscores DV+HDR10 under 4K HDR profile.
	hdrRank := decision.Rank([]decision.CandidateInput{
		{Title: "Movie.2024.2160p.UHD.BluRay.REMUX.DV.HDR10.TrueHD.Atmos-GRP", SizeGB: 60.0},
		{Title: "Movie.2024.2160p.UHD.BluRay.REMUX.DV.HDR10+.TrueHD.Atmos-GRP", SizeGB: 60.0},
	}, prof4k)
	if hdrRank[0].Score <= hdrRank[1].Score || !slices.Contains(hdrRank[0].Release.HDR, "HDR10+") {
		t.Fatalf("expected DV+HDR10+ to outscore DV+HDR10: %+v vs %+v", hdrRank[0], hdrRank[1])
	}

	// REPACK2 outscores plain REPACK, and REAL.PROPER outscores REPACK2.
	prof1080, _ := decision.FindProfile("1080p-direct")
	fixRank := decision.Rank([]decision.CandidateInput{
		{Title: "Show.S01E01.1080p.WEB-DL.H264-GRP", SizeGB: 2.0},
		{Title: "Show.S01E01.REPACK.1080p.WEB-DL.H264-GRP", SizeGB: 2.0},
		{Title: "Show.S01E01.REPACK2.1080p.WEB-DL.H264-GRP", SizeGB: 2.0},
		{Title: "Show.S01E01.REAL.PROPER.1080p.WEB-DL.H264-GRP", SizeGB: 2.0},
	}, prof1080)
	if !(fixRank[0].Score > fixRank[1].Score && fixRank[1].Score > fixRank[2].Score && fixRank[2].Score > fixRank[3].Score) {
		t.Fatalf("expected REAL.PROPER > REPACK2 > REPACK > original, got %d, %d, %d, %d",
			fixRank[0].Score, fixRank[1].Score, fixRank[2].Score, fixRank[3].Score)
	}

	// Expanded Edition normalization in techTail without false positives in titles.
	edCases := []struct {
		raw  string
		want string
	}{
		{"Dune.2021.2160p.IMAX.Enhanced.WEB-DL.HEVC-GRP.mkv", "IMAX Enhanced"},
		{"Blade.Runner.1982.Final.Cut.2160p.BluRay.HEVC-GRP.mkv", "Final Cut"},
		{"Spider-Man.2021.1080p.Open.Matte.WEB-DL.H264-GRP.mkv", "Open Matte"},
		{"Seven.Samurai.1954.Criterion.1080p.BluRay.x264-GRP.mkv", "Criterion"},
		{"Uncut.Gems.2019.1080p.BluRay.x264-GRP.mkv", "Standard"},
		{"Final.Destination.2000.1080p.BluRay.x264-GRP.mkv", "Standard"},
	}
	for _, c := range edCases {
		if got := decision.Parse(c.raw, 6.0).Edition; got != c.want {
			t.Errorf("Parse(%q).Edition = %q, want %q", c.raw, got, c.want)
		}
	}
}
