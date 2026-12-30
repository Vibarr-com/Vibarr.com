package subtext

import "testing"

func TestRenderVTTKeepsClassOnItalicBoldUnderline(t *testing.T) {
	text := "<i.loud>one</i> <b.name.big>two</b> <u.x>three</u>"
	want := "WEBVTT\n\n00:00:01.000 --> 00:00:02.000\n" + text + "\n"
	if out := RenderVTT("00:00:01.000 --> 00:00:02.000\n"+text+"\n", 0); out != want {
		t.Fatalf("got %q, want %q", out, want)
	}
	if out := RenderVTT("00:00:01.000 --> 00:00:02.000\n<iframe src=x>Hi<img.x>\n", 0); out != "WEBVTT\n\n00:00:01.000 --> 00:00:02.000\nHi\n" {
		t.Fatalf("lookalike tag kept: %q", out)
	}
}
