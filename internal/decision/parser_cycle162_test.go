package decision

import (
	"slices"
	"testing"
)

func TestCycle162DVRemuxAndProfile7Profile8HaveHDRFallback(t *testing.T) {
	// UHD Blu-ray Remux with DV is always Profile 7 (dual-layer HDR10 base) -> must NOT flag dv_no_fallback.
	remux := Parse("Dune.Part.Two.2024.2160p.UHD.BluRay.REMUX.DV.TrueHD.Atmos-FraMeSToR", 68.2)
	if !slices.Contains(remux.HDR, "DV") {
		t.Fatalf("expected DV in remux HDR, got %v", remux.HDR)
	}
	if slices.Contains(remux.Flags, "dv_no_fallback") {
		t.Fatalf("UHD Blu-ray Remux DV must NOT flag dv_no_fallback: %v", remux.Flags)
	}

	// Explicit Profile 8 / P8 / FEL web or bluray encode -> has HDR10 fallback.
	p8 := Parse("Movie.2025.2160p.WEB-DL.DV.P8.DDP5.1.H.265-FLUX", 18.0)
	if slices.Contains(p8.Flags, "dv_no_fallback") {
		t.Fatalf("DV P8 must NOT flag dv_no_fallback: %v", p8.Flags)
	}

	// Plain WEB-DL DV-only (Profile 5) -> MUST still flag dv_no_fallback!
	p5 := Parse("Movie.2025.2160p.WEB-DL.DV.P5.DDP5.1.H.265-FLUX", 18.0)
	if !slices.Contains(p5.Flags, "dv_no_fallback") {
		t.Fatalf("WEB-DL DV P5 MUST flag dv_no_fallback: %v", p5.Flags)
	}
}

func TestCycle162Stereoscopic3DFormatsFlaggedAndNotGroup(t *testing.T) {
	cases := []string{
		"Avatar.2009.1080p.BluRay.Half-SBS.x264-GROUP",
		"Gravity.2013.1080p.BluRay.HOU.DTS-GROUP",
		"Life.of.Pi.2012.1080p.BluRay.Half.OU.x264-GROUP",
		"Tron.Legacy.2010.1080p.BluRay.HTAB.x264-GROUP",
		"Dredd.2012.1080p.BluRay.MVC.REMUX-GROUP",
		"Avatar.2009.1080p.BluRay.Half-SBS",
	}
	for _, raw := range cases {
		p := Parse(raw, 10.0)
		if !slices.Contains(p.Flags, "3d") {
			t.Errorf("Parse(%q): expected 3d flag, got flags=%v", raw, p.Flags)
		}
		if p.Group == "SBS" || p.Group == "OU" || p.Group == "TAB" {
			t.Errorf("Parse(%q): 3D token leaked as Group=%q", raw, p.Group)
		}
	}
}

func TestCycle162EAC3ChannelDisambiguationAndReleaseGroups(t *testing.T) {
	// TrueHD 7.1 + E-AC-3 2.0 must parse DDP2.0 (not falsely grab 7.1 from TrueHD).
	r := Parse("Film.2025.2160p.UHD.BluRay.TrueHD.7.1.E-AC-3.2.0.H.265-NTb(1)", 22.0)
	if !slices.Contains(r.Audio, "DDP2.0") || slices.Contains(r.Audio, "DDP7.1") {
		t.Fatalf("expected DDP2.0 (not DDP7.1) from TrueHD.7.1.E-AC-3.2.0, got %v", r.Audio)
	}
	if r.Group != "NTb" {
		t.Fatalf("expected Group=NTb after stripping trailing (1), got %q", r.Group)
	}

	// Dotted P2P group and numeric Usenet repost suffixes (-Rakuv02, -Z0iDS3N).
	rYTS := Parse("Movie.2025.1080p.WEB-DL.x264-YTS.MX", 2.1)
	if rYTS.Group != "YTS.MX" {
		t.Fatalf("expected Group=YTS.MX, got %q", rYTS.Group)
	}
	rRepost := Parse("Movie.2025.2160p.WEB-DL.H.265-FLUX-Rakuv02", 16.0)
	if rRepost.Group != "FLUX" {
		t.Fatalf("expected Group=FLUX after stripping -Rakuv02, got %q", rRepost.Group)
	}
}
