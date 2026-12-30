package subtext

import "testing"

func TestRenderVTTMalformedTimings(t *testing.T) {
	cases := []struct {
		name, line, want string
		offset           int64
	}{
		{"no fraction", "00:00:01 --> 00:00:02", "00:00:01.000 --> 00:00:02.000", 0},
		{"no fraction one side", "00:00:01,5 --> 00:00:02", "00:00:01.500 --> 00:00:02.000", 0},
		{"no spaces", "00:00:01,000-->00:00:02,000", "00:00:01.000-->00:00:02.000", 0},
		{"minutes only", "01:02.5 --> 01:03.25", "00:01:02.500 --> 00:01:03.250", 0},
		{"overflowing fields", "00:99:99,999 --> 01:60:60,000", "01:40:39.999 --> 02:01:00.000", 0},
		{"coordinates untouched", "00:00:01,000 --> 00:00:02,000 X1:100 X2:200 Y1:10:20,5", "00:00:01.500 --> 00:00:02.500 X1:100 X2:200 Y1:10:20,5", 500},
		{"settings kept", "00:00:01.000 --> 00:00:02.000 line:10 align:start", "00:00:01.000 --> 00:00:02.000 line:10 align:start", 0},
		{"three digit hours", "100:00:00,000 --> 100:00:01,000", "100:00:00.000 --> 100:00:01.000", 0},
		{"negative shift clamps", "00:00:01,000 --> 00:00:02,000", "00:00:00.000 --> 00:00:00.500", -1500},
	}
	for _, tc := range cases {
		out := RenderVTT("1\n"+tc.line+"\nHi\n", tc.offset)
		want := "WEBVTT\n\n1\n" + tc.want + "\nHi\n"
		if out != want {
			t.Errorf("%s: got %q, want %q", tc.name, out, want)
		}
	}
}

func TestRenderVTTGarbageNeverPanics(t *testing.T) {
	inputs := []string{
		"", "\n", "\r", "-->", "--> -->", ":: --> ::", "00:00:00,000 -->", "--> 00:00:00,000",
		"99999999999999999999:00:00,000 --> 00:00:01,000", "<", "<<<<", "<>", "</>", "{\\", "{\\}", "STYLE", "STYLE\n",
		"\x00\x00\x00", "\ufeff\ufeff", "1\n00:00:01,000 --> 00:00:02,000\n<" + string(make([]byte, 4096)),
	}
	for _, in := range inputs {
		for _, off := range []int64{0, -1 << 63, 1<<63 - 1} {
			_ = RenderVTT(in, off)
			_ = RenderVTT(DecodeSubtitleText([]byte(in)), off)
		}
	}
}
