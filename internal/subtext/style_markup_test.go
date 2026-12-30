package subtext

import (
	"strings"
	"testing"
)

func TestRenderVTTStyleLineHiddenBehindTagStillRemoved(t *testing.T) {
	for _, first := range []string{"<x>STYLE", "STYLE<x>", "<!-- -->STYLE", "<font>STYLE</font> ", "{\\an8}<x>STYLE"} {
		out := RenderVTT(first+"\n::cue{background:url(https://tracker.example/p.png)}\n\n00:00:01,000 --> 00:00:02,000\nHi\n", 0)
		if strings.Contains(out, "STYLE") || strings.Contains(out, "tracker.example") {
			t.Errorf("%q: style block leaked:\n%s", first, out)
		}
		if !strings.Contains(out, "00:00:01.000 --> 00:00:02.000\nHi\n") {
			t.Errorf("%q: cue dropped:\n%s", first, out)
		}
	}
}
