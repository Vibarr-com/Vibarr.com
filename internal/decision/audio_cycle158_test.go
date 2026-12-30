package decision

import "testing"

func TestCycle158EAC3HyphenAndDTSXAudioParsing(t *testing.T) {
	p1 := Parse("Movie.2025.2160p.WEB-DL.E-AC-3.5.1.HDR10+.H.265-GRP", 18.0)
	if !containsSlice(p1.Audio, "DDP5.1") {
		t.Fatalf("expected E-AC-3 5.1 parsed as DDP5.1, got audio=%v", p1.Audio)
	}
	if !containsSlice(p1.HDR, "HDR10+") {
		t.Fatalf("expected HDR10+ parsed, got hdr=%v", p1.HDR)
	}

	p2 := Parse("Movie.2025.2160p.UHD.BluRay.REMUX.DV.HDR10+.DTSX-GRP", 64.0)
	if !containsSlice(p2.Audio, "DTS:X") {
		t.Fatalf("expected DTSX parsed as DTS:X, got audio=%v", p2.Audio)
	}
	if !containsSlice(p2.HDR, "DV") || !containsSlice(p2.HDR, "HDR10+") {
		t.Fatalf("expected hybrid DV + HDR10+, got hdr=%v", p2.HDR)
	}
}
