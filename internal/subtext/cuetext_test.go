package subtext

import "testing"

func TestRenderVTTCueTextMarkup(t *testing.T) {
	cases := []struct {
		name, text, want string
	}{
		{"lone less-than keeps the rest of the line", "I <3 you", "I &lt;3 you"},
		{"comparison", "if a < b and c > d", "if a &lt; b and c > d"},
		{"unterminated tag", "wait <i", "wait &lt;i"},
		{"script tag", "<script>alert(1)</script>Hi", "alert(1)Hi"},
		{"script with attributes", `<SCRIPT src="//x.example/a.js"></SCRIPT>Hi`, "Hi"},
		{"image with handler", `<img src=x onerror=alert(1)>Hi`, "Hi"},
		{"font tag", `<font color="#ff0000">Red</font>`, "Red"},
		{"html comment", "a<!-- x -->b", "ab"},
		{"italic kept", "<i>Hi</i> <b>there</b> <u>you</u>", "<i>Hi</i> <b>there</b> <u>you</u>"},
		{"uppercase italic", "<I>Hi</I>", "<i>Hi</i>"},
		{"voice and class kept", "<v Fred>Hi</v> <c.loud>there</c>", "<v Fred>Hi</v> <c.loud>there</c>"},
		{"karaoke timestamp kept", "one <00:00:01.500>two", "one <00:00:01.500>two"},
		{"lookalike tag dropped", "<iframe src=x>Hi", "Hi"},
		{"plain", "Tom & Jerry", "Tom & Jerry"},
	}
	for _, tc := range cases {
		out := RenderVTT("1\n00:00:01,000 --> 00:00:02,000\n"+tc.text+"\n", 0)
		want := "WEBVTT\n\n1\n00:00:01.000 --> 00:00:02.000\n" + tc.want + "\n"
		if out != want {
			t.Errorf("%s: got %q, want %q", tc.name, out, want)
		}
	}
}
