package media

import "testing"

func TestEvaluateFileAgainstRule(t *testing.T) {
	rule := ConvertRules{
		Enabled:           true,
		TargetPreset:      "1080p-hevc-direct",
		MinSizeGB:         4,
		SkipAlreadyTarget: true,
		ProtectHDR:        true,
	}

	// Small file skipped by size gate
	small := EvaluateFileAgainstRule(rule, "Movies/Small.mkv", "Small.mkv", 2<<30, &InspectResult{
		Video: []VideoStream{{Codec: "h264", Width: 1920, Height: 1080}},
	})
	if small.Matches {
		t.Fatalf("expected small file to be skipped, got %+v", small)
	}

	// Already HEVC skipped
	alreadyHEVC := EvaluateFileAgainstRule(rule, "Movies/HEVC.mkv", "HEVC.mkv", 8<<30, &InspectResult{
		Video: []VideoStream{{Codec: "hevc", Width: 1920, Height: 1080}},
	})
	if alreadyHEVC.Matches {
		t.Fatalf("expected already-HEVC file to be skipped, got %+v", alreadyHEVC)
	}

	// Large H.264 matches HEVC conversion gate
	bigH264 := EvaluateFileAgainstRule(rule, "Movies/Big.mkv", "Big.mkv", 12<<30, &InspectResult{
		Video: []VideoStream{{Codec: "h264", Width: 1920, Height: 1080}},
	})
	if !bigH264.Matches {
		t.Fatalf("expected large H.264 file to match, got %+v", bigH264)
	}

	// HDR source protected from 8-bit H.264 preset
	h264Rule := rule
	h264Rule.TargetPreset = "1080p-h264-compat"
	hdrFile := EvaluateFileAgainstRule(h264Rule, "Movies/HDR.mkv", "HDR.mkv", 20<<30, &InspectResult{
		Video: []VideoStream{{Codec: "hevc", Width: 3840, Height: 2160, HDR: "HDR10"}},
	})
	if hdrFile.Matches {
		t.Fatalf("expected HDR file to be protected from 8-bit H.264 preset, got %+v", hdrFile)
	}
}
