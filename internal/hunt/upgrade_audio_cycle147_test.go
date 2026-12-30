package hunt

import (
	"testing"

	"github.com/vibarr/vibarr/internal/decision"
)

func TestCycle147EvaluateSlotUpgradePreservesAudioBonusPreventingLoop(t *testing.T) {
	prof, ok := decision.FindProfile("2160p-dv-remux")
	if !ok {
		t.Fatalf("missing 2160p-dv-remux profile")
	}

	// Existing scanned-from-disk 2160p WEB-DL with DV + Atmos + TrueHD (no lastRelease in downloads table).
	mqWithAudio := `{"resolution":"2160p","source":"web-dl","codec":"hevc","hdr":["DV","HDR10"],"audio":["Atmos","TrueHD"]}`
	mqNoAudio := `{"resolution":"2160p","source":"web-dl","codec":"hevc","hdr":["DV","HDR10"]}`

	needsWith, minWith, _ := evaluateSlotUpgrade(mqWithAudio, "Movies/Dune (2024)/Dune (2024) - [4K].mkv", "", 22<<30, prof)
	needsWithout, minWithout, _ := evaluateSlotUpgrade(mqNoAudio, "Movies/Dune (2024)/Dune (2024) - [4K].mkv", "", 22<<30, prof)
	if !needsWith || !needsWithout {
		t.Fatalf("expected 2160p WEB-DL below top source Remux to be upgrade-eligible")
	}
	if minWith <= minWithout {
		t.Fatalf("expected measured_quality audio (Atmos+TrueHD) to raise minUpgradeScore (%d > %d) so lower/equal audio cannot loop", minWith, minWithout)
	}

	// Also verify filePath audio tags are honored even when measured_quality lacks audio (legacy scanned rows).
	_, minFromPath, _ := evaluateSlotUpgrade(mqNoAudio, "Movies/Dune (2024)/Dune.2024.2160p.WEB-DL.DV.HDR10.TrueHD.Atmos.HEVC.mkv", "", 22<<30, prof)
	if minFromPath < minWith {
		t.Fatalf("expected filePath audio tags to yield minScore >= %d, got %d", minWith, minFromPath)
	}

	// An identical 2160p WEB-DL Atmos release MUST NOT beat minWith (prevents an upgrade loop).
	sameCand := decision.Evaluate(decision.Parse("Dune.2024.2160p.WEB-DL.DV.HDR10.TrueHD.Atmos.HEVC-GRP", 22), prof)
	if sameCand.Score >= minWith {
		t.Fatalf("identical WEB-DL Atmos candidate score %d should be < minUpgradeScore %d", sameCand.Score, minWith)
	}
}
