package subtext

import (
	"strings"
	"testing"
)

func TestRenderVTTStripsStyleBlocks(t *testing.T) {
	input := "WEBVTT\n\nSTYLE\n::cue {\n  background-image: url(https://tracker.example/pixel.png);\n  color: red;\n}\n\n1\n00:00:01.000 --> 00:00:03.000\nHello world\n"
	out := RenderVTT(input, 0)
	if strings.Contains(out, "STYLE") || strings.Contains(out, "background-image") || strings.Contains(out, "tracker.example") {
		t.Fatalf("WebVTT STYLE block leaked into rendered output:\n%s", out)
	}
	if !strings.Contains(out, "00:00:01.000 --> 00:00:03.000\nHello world\n") {
		t.Fatalf("valid cue after STYLE block was dropped:\n%s", out)
	}
}

func TestRenderVTTPreservesDialogueArrowsAndHighPrecisionMS(t *testing.T) {
	input := "1\n00:00:01,5000 --> 00:00:02,1259\nStep 00:00:01,500 --> go right\n"
	out := RenderVTT(input, 500)
	if !strings.Contains(out, "00:00:02.000 --> 00:00:02.625\n") {
		t.Fatalf("4-digit fractional timestamp not normalized/shifted cleanly:\n%s", out)
	}
	if !strings.Contains(out, "Step 00:00:01,500 --&gt; go right\n") {
		t.Fatalf("timestamp in a dialogue line was unexpectedly shifted:\n%s", out)
	}
}

func TestDecodeSubtitleTextBOMlessUTF16(t *testing.T) {
	// "1\n00:00:01,000 --> 00:00:02,000\nHi\n" in UTF-16LE without BOM.
	plain := "1\n00:00:01,000 --> 00:00:02,000\nHi\n"
	le := make([]byte, 0, len(plain)*2)
	be := make([]byte, 0, len(plain)*2)
	for i := 0; i < len(plain); i++ {
		le = append(le, plain[i], 0)
		be = append(be, 0, plain[i])
	}
	if got := DecodeSubtitleText(le); got != plain {
		t.Fatalf("BOM-less UTF-16LE decode = %q, want %q", got, plain)
	}
	if got := DecodeSubtitleText(be); got != plain {
		t.Fatalf("BOM-less UTF-16BE decode = %q, want %q", got, plain)
	}
}
