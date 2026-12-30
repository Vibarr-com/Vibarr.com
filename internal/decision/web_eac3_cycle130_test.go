package decision_test

import (
	"slices"
	"testing"

	"github.com/vibarr/vibarr/internal/decision"
)

// WEB releases with DV/HDR before WEB and EAC3 audio
// must parse as web-dl (never misclassified as hdtv).
func TestParseWEBEAC3WithDVHDRNotHDTV(t *testing.T) {
	cases := []string{
		"Example.Movie.2026.MULTi.VFF.AD.2160p.DV.HDR.WEB.EAC3.5.1.Atmos.H265-FRQC",
		"Example.Movie.2026.2160p.DV.HDR.WEB.EAC3.5.1.Atmos.H265-FRQC",
		"Dune.Part.Two.2024.2160p.HDR10Plus.DV.WEB.DDP5.1.Atmos.H.265-GROUP",
	}
	for _, raw := range cases {
		p := decision.Parse(raw, 18.5)
		if p.Resolution != "2160p" {
			t.Errorf("%q: Resolution=%q want 2160p", raw, p.Resolution)
		}
		if p.Source != "web-dl" {
			t.Errorf("%q: Source=%q want web-dl (must not be hdtv/unknown)", raw, p.Source)
		}
		if p.Codec != "hevc" {
			t.Errorf("%q: Codec=%q want hevc", raw, p.Codec)
		}
		if !slices.Contains(p.HDR, "DV") {
			t.Errorf("%q: expected DV in HDR=%v", raw, p.HDR)
		}
		if !slices.Contains(p.Audio, "Atmos") || !slices.Contains(p.Audio, "DDP5.1") {
			t.Errorf("%q: expected Atmos and DDP5.1 in Audio=%v", raw, p.Audio)
		}
	}
}
