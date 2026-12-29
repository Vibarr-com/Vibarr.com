package decision

import "testing"

func TestDecisionCAMBypassRERIPTechTailAndNumericBracket(t *testing.T) {
	prof, ok := FindProfile("1080p-direct")
	if !ok {
		t.Fatal("missing 1080p-direct profile")
	}

	// Fake releases mixing WEB-DL with CAM/HD-CAM/HD-TS must be hard-rejected.
	for _, bad := range []string{
		"Movie.2025.1080p.WEB-DL.CAMRip.x264-FAKE",
		"Movie.2025.1080p.HD-CAM.WEB-DL.x264-FAKE",
		"Movie.2025.1080p.HD.CAM.x264-FAKE",
		"Movie.2025.1080p.HD-TS.x264-FAKE",
		"Movie.2025.1080p.Tele-Sync.x264-FAKE",
	} {
		v := Evaluate(Parse(bad, 2.5), prof)
		if v.Accepted {
			t.Errorf("fake release %q should be rejected, got accepted (flags=%v)", bad, v.Release.Flags)
		}
	}

	// Movie title containing "Upscale" or "Hardcoded" before year must not trigger false hard-rejects.
	good := Parse("The.Upscale.Life.2024.1080p.WEB-DL.H265-GRP", 4.0)
	if v := Evaluate(good, prof); !v.Accepted {
		t.Fatalf("clean movie %q falsely rejected: %+v", good.Raw, v)
	}

	// RERIP sets the repack flag.
	rerip := Parse("Dune.2021.1080p.WEB-DL.RERIP.x264-GRP", 5.0)
	if !containsSlice(rerip.Flags, "repack") {
		t.Fatalf("expected RERIP to set repack flag, got flags=%v", rerip.Flags)
	}

	// Leading numeric year bracket "[2021]" must NOT be parsed as release group; real anime group still works.
	yr := Parse("[2021] Dune 1080p WEB-DL", 4.0)
	if yr.Group != "" {
		t.Fatalf("leading year bracket parsed as group %q, want empty", yr.Group)
	}
	anime := Parse("[SubsPlease] Frieren - 01 [1080p]", 1.2)
	if anime.Group != "SubsPlease" {
		t.Fatalf("anime group = %q, want SubsPlease", anime.Group)
	}
}
