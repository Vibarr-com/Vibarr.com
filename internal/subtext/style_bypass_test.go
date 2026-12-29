package subtext

import (
	"strings"
	"testing"
)

func TestRenderVTTBlocksObfuscatedStyleHeader(t *testing.T) {
	cases := []string{
		"{\\x}STYLE\n::cue{background:url(https://attacker.example/track.png)}\n\n1\n00:00:01,000 --> 00:00:02,000\nHello world\n",
		"STYLE{\\an8}\n::cue{color:transparent}\n\n1\n00:00:01,000 --> 00:00:02,000\nHello world\n",
	}
	for _, raw := range cases {
		out := RenderVTT(raw, 0)
		if strings.Contains(out, "STYLE") {
			t.Errorf("RenderVTT allowed obfuscated STYLE block through:\n%s", out)
		}
		if strings.Contains(out, "attacker.example") || strings.Contains(out, "transparent") {
			t.Errorf("RenderVTT leaked CSS body from obfuscated STYLE block:\n%s", out)
		}
		if !strings.Contains(out, "Hello world") {
			t.Errorf("RenderVTT dropped normal cue after stripped STYLE block:\n%s", out)
		}
	}
}
