package subtext

import (
	"strings"
	"testing"
)

func TestRenderVTTKeepsDialogueThatSaysStyle(t *testing.T) {
	in := "1\n00:00:01,000 --> 00:00:02,000\nSTYLE\nis everything\n\n2\n00:00:03,000 --> 00:00:04,000\nWEBVTT is a format\n"
	out := RenderVTT(in, 0)
	for _, want := range []string{"00:00:02.000\nSTYLE\nis everything\n", "WEBVTT is a format\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("dialogue %q was dropped:\n%s", want, out)
		}
	}
}

func TestRenderVTTStyleBlockBeforeCuesStillRemoved(t *testing.T) {
	in := "WEBVTT\n\nNOTE x\n\nSTYLE\n::cue{color:red}\n\nSTYLE\n::cue{color:blue}\n\n00:00:01.000 --> 00:00:02.000\nHi\n"
	out := RenderVTT(in, 0)
	if strings.Contains(out, "STYLE") || strings.Contains(out, "::cue") {
		t.Fatalf("style block leaked:\n%s", out)
	}
	if strings.Count(out, "WEBVTT") != 1 {
		t.Fatalf("header repeated:\n%s", out)
	}
}

func TestRenderVTTStyleBlockAfterUnplayableTimingStillRemoved(t *testing.T) {
	for _, timing := range []string{
		"00:00:01,000 --> 00:00:02,0000000",
		"00:00:01,000 --> 00:00:025",
		"00:00:01,000 --> 00:00:02,000123456789",
	} {
		out := RenderVTT(timing+"\nHi\n\nSTYLE\n::cue{background:url(https://tracker.example/p.png)}\n\n00:00:03,000 --> 00:00:04,000\nBye\n", 0)
		if strings.Contains(out, "STYLE") || strings.Contains(out, "tracker.example") {
			t.Errorf("%q: style block leaked:\n%s", timing, out)
		}
		if !strings.Contains(out, "Bye") {
			t.Errorf("%q: later cue dropped:\n%s", timing, out)
		}
	}
}
