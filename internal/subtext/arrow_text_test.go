package subtext

import "testing"

func TestRenderVTTHandDrawnArrowsStayInDialogue(t *testing.T) {
	cases := []struct {
		name, text, want string
	}{
		{"left and right arrows", "A <- B -> C", "A &lt;- B -> C"},
		{"long arrows", "<-- look -->", "&lt;-- look --&gt;"},
		{"comment still removed", "a<!-- x -->b", "ab"},
		{"declaration still removed", "<!DOCTYPE html><?xml version=\"1.0\"?>Hi", "Hi"},
		{"closing tag still removed", "Hi</font>", "Hi"},
	}
	for _, tc := range cases {
		out := RenderVTT("1\n00:00:01,000 --> 00:00:02,000\n"+tc.text+"\n", 0)
		want := "WEBVTT\n\n1\n00:00:01.000 --> 00:00:02.000\n" + tc.want + "\n"
		if out != want {
			t.Errorf("%s: got %q, want %q", tc.name, out, want)
		}
	}
}
