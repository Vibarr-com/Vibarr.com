package subtext

import (
	"strings"
	"testing"
)

func TestRenderVTTArrowInDialogueDoesNotEndCue(t *testing.T) {
	out := RenderVTT("1\n00:00:01,000 --> 00:00:02,000\nGo --> that way\nsecond line\n", 0)
	body := strings.SplitN(out, "00:00:02.000\n", 2)[1]
	if strings.Contains(body, "-->") {
		t.Fatalf("arrow left in cue text ends the cue in players:\n%s", out)
	}
	if !strings.Contains(body, "Go --&gt; that way\nsecond line\n") {
		t.Fatalf("dialogue changed beyond the arrow:\n%s", out)
	}
}
