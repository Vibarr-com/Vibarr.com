package media_test

import (
	"testing"

	"github.com/vibarr/vibarr/internal/media"
)

func TestGroundTruthDetectsFake4KAndTruncation(t *testing.T) {
	fake4KJSON := []byte(`{
		"format": {"duration": "1200.0", "size": "4000000000"},
		"streams": [
			{"codec_type": "video", "codec_name": "hevc", "width": 1920, "height": 1080, "color_transfer": "bt709"},
			{"codec_type": "audio", "codec_name": "aac", "tags": {"language": "eng"}}
		]
	}`)

	res, err := media.AnalyzeProbeJSON("/data/media/Dune.2024.2160p.DV.REMUX.mkv", 4_000_000_000, fake4KJSON, 90.0)
	if err != nil {
		t.Fatalf("AnalyzeProbeJSON: %v", err)
	}
	if res.VerifiedOK {
		t.Fatalf("expected fake 4K + truncated file to fail ground-truth verification")
	}
	if len(res.Warnings) < 2 {
		t.Fatalf("expected resolution + DV + truncation warnings, got %v", res.Warnings)
	}
}
