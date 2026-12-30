package media

import (
	"encoding/json"
	"math"
	"testing"
)

func TestInspectResultStaysEncodableWithNonFiniteNumbers(t *testing.T) {
	for name, raw := range map[string]string{
		"stream length tag":   `{"format":{"format_name":"matroska,webm","duration":"20.0"},"streams":[{"index":0,"codec_type":"video","codec_name":"h264","width":320,"height":240,"tags":{"DURATION":"inf:00:01.00000000"}}]}`,
		"stream length field": `{"format":{"format_name":"mov,mp4","duration":"20.0"},"streams":[{"index":0,"codec_type":"video","codec_name":"h264","width":320,"height":240,"duration":"inf"}]}`,
		"container length":    `{"format":{"format_name":"mov,mp4","duration":"inf"},"streams":[{"index":0,"codec_type":"video","codec_name":"h264","width":320,"height":240}]}`,
		"not a number":        `{"format":{"format_name":"mov,mp4","duration":"nan"},"streams":[{"index":0,"codec_type":"audio","codec_name":"aac","duration":"nan"}]}`,
		"frame rate":          `{"format":{"format_name":"mov,mp4","duration":"20.0"},"streams":[{"index":0,"codec_type":"video","codec_name":"h264","width":320,"height":240,"r_frame_rate":"inf/1","avg_frame_rate":"inf"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			res, err := AnalyzeStreamsJSON("a.mkv", 100, []byte(raw))
			if err != nil {
				t.Fatalf("analyze: %v", err)
			}
			if _, err := json.Marshal(res); err != nil {
				t.Errorf("inspect result cannot be sent as JSON: %v", err)
			}
			probe, err := AnalyzeProbeJSON("a.mkv", 100, []byte(raw), 0)
			if err != nil {
				t.Fatalf("probe: %v", err)
			}
			if _, err := json.Marshal(probe); err != nil {
				t.Errorf("probe result cannot be sent as JSON: %v", err)
			}
		})
	}
}

func TestProbeNumberParsingIgnoresNonFiniteValues(t *testing.T) {
	for _, raw := range []string{"inf", "+Inf", "-inf", "nan", "infinity", ""} {
		if got := parseFinite(raw); got != 0 {
			t.Errorf("parseFinite(%q) = %v; want 0", raw, got)
		}
		if got := streamDurationSeconds(raw, map[string]string{"DURATION": raw + ":00:01.0"}); got != 0 {
			t.Errorf("streamDurationSeconds(%q) = %v; want 0", raw, got)
		}
		for _, fps := range []string{raw, raw + "/1"} {
			if got := parseFPS(fps); got != 0 || math.IsNaN(got) {
				t.Errorf("parseFPS(%q) = %v; want 0", fps, got)
			}
		}
	}
	if got := parseFinite(" 12.5 "); got != 12.5 {
		t.Errorf("parseFinite = %v; want 12.5", got)
	}
	if got := streamDurationSeconds("", map[string]string{"DURATION": "01:58:03.120000000"}); math.Abs(got-7083.12) > 0.001 {
		t.Errorf("stream length from tag = %v; want 7083.12", got)
	}
	if got := parseFPS("24000/1001"); got != 23.976 {
		t.Errorf("parseFPS = %v; want 23.976", got)
	}
}
