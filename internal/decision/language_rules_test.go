package decision_test

import (
	"slices"
	"testing"

	"github.com/vibarr/vibarr/internal/decision"
)

func TestLanguageParsingAndWantedLanguageScoring(t *testing.T) {
	// Title words before the year must never trigger language tags.
	titleOnly := decision.Parse("The.French.Dispatch.2021.1080p.BluRay.x264-GRP", 8.0)
	if len(titleOnly.Languages) != 0 {
		t.Fatalf("expected no language tags for The French Dispatch, got %v", titleOnly.Languages)
	}

	// [Multi-Subs] is subtitles, not multi-audio.
	multiSubs := decision.Parse("[Jonas] Vinland Saga - S02E24 [1080p][HEVC x265 10bit][Multi-Subs]", 1.2)
	if slices.Contains(multiSubs.Languages, "multi") {
		t.Fatalf("Multi-Subs must not be parsed as multi audio, got %v", multiSubs.Languages)
	}

	// Dubbed + Atmos must NOT outrank a clean original release on default profile.
	prof, ok := decision.FindProfile("2160p-dv-remux")
	if !ok {
		t.Fatal("2160p-dv-remux not found")
	}
	orig := decision.Parse("Dune.2021.2160p.UHD.BluRay.REMUX.DV.HDR.HEVC-GRP", 45.0)
	dubAtmos := decision.Parse("Dune.2021.GERMAN.DUBBED.2160p.UHD.BluRay.REMUX.DV.HDR.TrueHD.Atmos.HEVC-GRP", 45.0)
	if !slices.Contains(dubAtmos.Languages, "german") || !slices.Contains(dubAtmos.Languages, "dubbed") {
		t.Fatalf("expected german + dubbed tags, got %v", dubAtmos.Languages)
	}
	origV := decision.Evaluate(orig, prof)
	dubV := decision.Evaluate(dubAtmos, prof)
	if dubV.Score >= origV.Score {
		t.Fatalf("dubbed+Atmos (%d) must not outrank original (%d)", dubV.Score, origV.Score)
	}

	// MULTi and German.DL (dual language) carry original audio too and are not penalized.
	multi := decision.Parse("Dune.2021.MULTi.2160p.UHD.BluRay.REMUX.DV.HDR.TrueHD.Atmos.HEVC-GRP", 45.0)
	if !slices.Contains(multi.Languages, "multi") {
		t.Fatalf("expected multi tag, got %v", multi.Languages)
	}
	multiV := decision.Evaluate(multi, prof)
	if multiV.Score < origV.Score {
		t.Fatalf("MULTi+Atmos (%d) should not be penalized below plain original (%d)", multiV.Score, origV.Score)
	}

	// Explicit WantedLanguages prefers matching language and penalizes non-matching single-language releases.
	deProf := prof
	deProf.WantedLanguages = []string{"german"}
	deRel := decision.Parse("Dune.2021.GERMAN.2160p.UHD.BluRay.REMUX.HEVC-GRP", 45.0)
	frRel := decision.Parse("Dune.2021.FRENCH.2160p.UHD.BluRay.REMUX.HEVC-GRP", 45.0)
	deV := decision.Evaluate(deRel, deProf)
	frV := decision.Evaluate(frRel, deProf)
	if deV.Score <= frV.Score {
		t.Fatalf("expected German (%d) > French (%d) when WantedLanguages=[german]", deV.Score, frV.Score)
	}
}
