package subtext

import (
	"strings"
	"testing"
	"time"
)

func TestRenderVTTLargeHostileInputStaysBounded(t *testing.T) {
	const size = 1 << 20
	inputs := map[string]string{
		"open angle brackets": strings.Repeat("<", size),
		"unclosed tags":       strings.Repeat("<a", size/2),
		"unclosed overrides":  strings.Repeat("{\\", size/2),
		"one long line":       "1\n00:00:01,000 --> 00:00:02,000\n" + strings.Repeat("x<i>", size/4),
		"many timing lines":   strings.Repeat("00:00:01,000 --> 00:00:02,000\n", size/30),
		"digits and colons":   strings.Repeat("00:", size/3),
		"arrows":              strings.Repeat("-->", size/3),
		"blank lines":         strings.Repeat("\r", size),
	}
	for name, in := range inputs {
		start := time.Now()
		out := RenderVTT(DecodeSubtitleText([]byte(in)), 1234)
		if d := time.Since(start); d > 30*time.Second {
			t.Errorf("%s: took %v", name, d)
		}
		if len(out) > 4*len(in)+16 {
			t.Errorf("%s: output grew from %d to %d bytes", name, len(in), len(out))
		}
	}
}
