package decision

import (
	"slices"
	"testing"
)

func TestCycle163BRDiskHardRejectedAcrossBuiltins(t *testing.T) {
	discTitles := []string{
		"Dune.Part.Two.2024.2160p.UHD.BluRay.BDMV-GRP",
		"Dune.Part.Two.2024.2160p.COMPLETE.UHD.BLURAY-GRP",
		"Dune.Part.Two.2024.1080p.BluRay.BD50-GRP",
		"Movie.2024.2160p.BluRay.iso",
		"Classic.1999.DVD9.VIDEO_TS-GRP",
	}
	for _, prof := range BuiltinProfiles() {
		for _, raw := range discTitles {
			rel := Parse(raw, 45.0)
			if rel.Source != "br_disk" || !slices.Contains(rel.Flags, "br_disk") {
				t.Fatalf("Parse(%q): expected source=br_disk + br_disk flag, got source=%q flags=%v", raw, rel.Source, rel.Flags)
			}
			v := Evaluate(rel, prof)
			if v.Accepted {
				t.Fatalf("profile %q must reject raw disc %q, got accepted score=%d", prof.ID, raw, v.Score)
			}
		}
	}
	// Normal REMUX containing BD50/UHD must NOT be flagged as br_disk.
	remux := Parse("Dune.Part.Two.2024.2160p.UHD.BluRay.REMUX.DV.TrueHD.Atmos-FraMeSToR", 68.0)
	if remux.Source != "remux" || slices.Contains(remux.Flags, "br_disk") {
		t.Fatalf("REMUX falsely flagged as br_disk: source=%q flags=%v", remux.Source, remux.Flags)
	}
}

func TestCycle163TieredAudioAndStreamingServiceTieBreaker(t *testing.T) {
	prof, _ := FindProfile("2160p-dv-remux")
	ranked := Rank([]CandidateInput{
		{Title: "Movie.2025.2160p.WEB-DL.DDP5.1.H.265-GRP", SizeGB: 18},
		{Title: "Movie.2025.2160p.WEB-DL.DDP5.1.Atmos.H.265-GRP", SizeGB: 18},
		{Title: "Movie.2025.2160p.WEB-DL.TrueHD.H.265-GRP", SizeGB: 18},
		{Title: "Movie.2025.2160p.WEB-DL.TrueHD.Atmos.H.265-GRP", SizeGB: 18},
	}, prof)
	if !(ranked[0].Score > ranked[1].Score && ranked[1].Score > ranked[2].Score && ranked[2].Score > ranked[3].Score) {
		t.Fatalf("expected strict audio tier order (TrueHD Atmos > TrueHD > DD+ Atmos > DDP5.1), got scores %d, %d, %d, %d",
			ranked[0].Score, ranked[1].Score, ranked[2].Score, ranked[3].Score)
	}

	// Streaming service tie-breaker: Apple TV+ / Movies Anywhere > Amazon > Peacock > generic WEB-DL.
	webProf, _ := FindProfile("4k-web-compact")
	webRank := Rank([]CandidateInput{
		{Title: "Show.2025.2160p.WEB-DL.DDP5.1.H.265-FLUX", SizeGB: 12},
		{Title: "Show.2025.2160p.PCOK.WEB-DL.DDP5.1.H.265-FLUX", SizeGB: 12},
		{Title: "Show.2025.2160p.AMZN.WEB-DL.DDP5.1.H.265-FLUX", SizeGB: 12},
		{Title: "Show.2025.2160p.ATVP.WEB-DL.DDP5.1.H.265-FLUX", SizeGB: 12},
	}, webProf)
	if webRank[0].Release.StreamingService != "Apple TV+" ||
		webRank[1].Release.StreamingService != "Amazon" ||
		webRank[2].Release.StreamingService != "Peacock" ||
		!(webRank[0].Score > webRank[1].Score && webRank[1].Score > webRank[2].Score && webRank[2].Score > webRank[3].Score) {
		t.Fatalf("streaming service tie-breaker mismatch: %+v", webRank)
	}
}

func TestCycle163AvoidHDX265DVNoFallbackRejectAndLQGroupScope(t *testing.T) {
	// 1. AvoidHDX265 deprioritizes 1080p x265 relative to 1080p x264, without penalizing 4K x265.
	hdQuality := IntentProfile{
		ID:                 "hd-quality",
		Name:               "1080p Quality",
		PreferredRes:       "1080p",
		AllowedRes:         []string{"2160p", "1080p"},
		PreferredSources:   []string{"bluray", "web-dl"},
		PreferCompactCodec: false,
		AvoidHDX265:        true,
		MaxSizeGB:          20,
		HardRejectFlags:    []string{"sample", "br_disk"},
	}
	v264 := Evaluate(Parse("Movie.2025.1080p.BluRay.x264-SPARKS", 10), hdQuality)
	v265 := Evaluate(Parse("Movie.2025.1080p.BluRay.x265-SPARKS", 10), hdQuality)
	if !v264.Accepted || !v265.Accepted || v264.Score <= v265.Score {
		t.Fatalf("expected 1080p x264 (%d) > 1080p x265 (%d) when AvoidHDX265=true", v264.Score, v265.Score)
	}
	// Quality profile (PreferCompactCodec=false) deprioritizes micro-encode group YTS.MX; Compact profile does NOT.
	vLQQuality := Evaluate(Parse("Movie.2025.1080p.BluRay.x264-YTS.MX", 2.0), hdQuality)
	if vLQQuality.Score >= v264.Score {
		t.Fatalf("expected YTS.MX (%d) < SPARKS (%d) on quality profile", vLQQuality.Score, v264.Score)
	}
	compactProf, _ := FindProfile("1080p-direct")
	vLQCompact := Evaluate(Parse("Movie.2025.1080p.BluRay.x264-YTS.MX", 2.0), compactProf)
	vStdCompact := Evaluate(Parse("Movie.2025.1080p.BluRay.x264-SPARKS", 2.0), compactProf)
	if vLQCompact.Score != vStdCompact.Score {
		t.Fatalf("compact profile must NOT penalize YTS.MX (%d vs %d)", vLQCompact.Score, vStdCompact.Score)
	}

	// 2. Non-DV Samsung-safe profile can hard-reject dv_no_fallback (Profile 5) while accepting DV+HDR10.
	nonDV := IntentProfile{
		ID:               "4k-non-dv-safe",
		Name:             "4K Non-DV Safe",
		PreferredRes:     "2160p",
		AllowedRes:       []string{"2160p"},
		PreferredSources: []string{"web-dl", "bluray"},
		PreferHDR:        true,
		HardRejectFlags:  []string{"sample", "br_disk", "dv_no_fallback"},
	}
	if _, err := Validate(nonDV); err != nil {
		t.Fatalf("Validate(nonDV) failed: %v", err)
	}
	vP5 := Evaluate(Parse("Movie.2025.2160p.WEB-DL.DV.DDP5.1.H.265-FLUX", 18), nonDV)
	vP8 := Evaluate(Parse("Movie.2025.2160p.WEB-DL.DV.HDR10.DDP5.1.H.265-FLUX", 18), nonDV)
	if vP5.Accepted {
		t.Fatalf("expected DV Profile 5 rejected when dv_no_fallback is in HardRejectFlags")
	}
	if !vP8.Accepted {
		t.Fatalf("expected DV+HDR10 accepted on non-DV safe profile: %+v", vP8)
	}
}
