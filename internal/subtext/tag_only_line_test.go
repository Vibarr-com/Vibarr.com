package subtext

import "testing"

func TestRenderVTTTagOnlyLineDoesNotEndCue(t *testing.T) {
	in := "1\n00:00:01,000 --> 00:00:02,000\n<font color=\"#ffff00\">\nHello\n</font>\nthere\n\n2\n00:00:03,000 --> 00:00:04,000\nBye\n"
	want := "WEBVTT\n\n1\n00:00:01.000 --> 00:00:02.000\nHello\nthere\n\n2\n00:00:03.000 --> 00:00:04.000\nBye\n"
	if out := RenderVTT(in, 0); out != want {
		t.Fatalf("got %q, want %q", out, want)
	}
}
