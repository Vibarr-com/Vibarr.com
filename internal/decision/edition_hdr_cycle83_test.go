package decision

import "testing"

func TestEditionTechTailAndHDRVariants_cycle83(t *testing.T) {
	// Real title containing "Extended" must NOT be tagged Edition="Extended".
	p1 := Parse("Extended.Family.S01E01.1080p.WEB-DL.H264-GRP", 1.2)
	if p1.Edition != "Standard" {
		t.Fatalf("Extended Family should stay Standard edition, got %q", p1.Edition)
	}

	// Actual Extended cut in tech tail IS tagged Edition="Extended".
	p2 := Parse("The.Lord.of.the.Rings.2001.Extended.2160p.BluRay.HEVC-GRP", 18.0)
	if p2.Edition != "Extended" {
		t.Fatalf("expected Extended edition, got %q", p2.Edition)
	}

	// Dolby-Vision & HDR10.Plus hyphen/dot variants detected cleanly.
	p3 := Parse("Dune.Part.Two.2024.2160p.Dolby-Vision.HDR10.Plus.WEB-DL.H265-GRP", 22.0)
	if !containsSlice(p3.HDR, "DV") || !containsSlice(p3.HDR, "HDR10+") {
		t.Fatalf("expected DV + HDR10+, got %v", p3.HDR)
	}
}
