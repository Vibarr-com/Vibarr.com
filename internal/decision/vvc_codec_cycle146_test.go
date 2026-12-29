package decision

import "testing"

func TestCycle146VVCH266CodecParsingAndCompactBonus(t *testing.T) {
	for _, title := range []string{
		"Dune.Part.Two.2024.2160p.WEB-DL.DDP5.1.HDR.VVC-GRP",
		"Dune.Part.Two.2024.1080p.BluRay.H.266.DDP5.1-GRP",
		"Dune.Part.Two.2024.1080p.WEB-DL.x266-GRP",
	} {
		rel := Parse(title, 6.5)
		if rel.Codec != "vvc" {
			t.Errorf("Parse(%q).Codec = %q, want vvc", title, rel.Codec)
		}
		if rel.Group != "GRP" {
			t.Errorf("Parse(%q).Group = %q, want GRP", title, rel.Group)
		}
	}

	// Compact-codec profile should award VVC the same compact codec preference as HEVC/AV1.
	prof, ok := FindProfile("4k-web-compact")
	if !ok {
		t.Fatalf("missing 4k-web-compact profile")
	}
	vVVC := Evaluate(Parse("Dune.Part.Two.2024.2160p.WEB-DL.DDP5.1.HDR.VVC-GRP", 10), prof)
	vH264 := Evaluate(Parse("Dune.Part.Two.2024.2160p.WEB-DL.DDP5.1.HDR.H.264-GRP", 10), prof)
	if !vVVC.Accepted || vVVC.Score <= vH264.Score {
		t.Fatalf("expected VVC (%d, accepted=%v) to score higher than H264 (%d) on compact profile", vVVC.Score, vVVC.Accepted, vH264.Score)
	}
}
