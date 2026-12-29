package importer

import (
	"encoding/json"
	"testing"
)

func TestCycle147BuildMeasuredQualityJSONPreservesAudio(t *testing.T) {
	// Obfuscated video filename inherits audio from release title.
	raw := buildMeasuredQualityJSON("Dune.Part.Two.2024.2160p.UHD.BluRay.REMUX.DV.TrueHD.Atmos-GRP", "a1b2c3d4e5f6a1b2c3d4e5f6.mkv", 65<<30)
	var mq struct {
		Resolution string   `json:"resolution"`
		Source     string   `json:"source"`
		Codec      string   `json:"codec"`
		HDR        []string `json:"hdr"`
		Audio      []string `json:"audio"`
	}
	if err := json.Unmarshal([]byte(raw), &mq); err != nil {
		t.Fatalf("unmarshal measured_quality: %v", err)
	}
	if mq.Resolution != "2160p" || mq.Source != "remux" || len(mq.Audio) == 0 {
		t.Fatalf("expected resolution=2160p source=remux and non-empty audio, got %+v", mq)
	}

	// Bare release title falls back to video filename for audio tags.
	raw2 := buildMeasuredQualityJSON("Dune Part Two", "Dune.Part.Two.2024.1080p.WEB-DL.DDP5.1.Atmos.H.265.mkv", 8<<30)
	var mq2 struct {
		Audio []string `json:"audio"`
	}
	if err := json.Unmarshal([]byte(raw2), &mq2); err != nil {
		t.Fatalf("unmarshal mq2: %v", err)
	}
	if len(mq2.Audio) == 0 {
		t.Fatalf("expected audio fallback from videoBase, got %s", raw2)
	}
}
