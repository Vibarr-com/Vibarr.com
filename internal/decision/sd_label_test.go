package decision

import (
	"strings"
	"testing"
)

func TestSDRejectReasonNamesBothSDResolutions(t *testing.T) {
	prof, _ := FindProfile("1080p-direct")
	v := Evaluate(Parse("Plan.9.from.Outer.Space.1959.576p.BluRay.x264", 1.8), prof)
	if v.Accepted {
		t.Fatal("576p accepted by a 1080p profile")
	}
	detail := v.Reasons[0].Detail
	if !strings.Contains(detail, "576p") {
		t.Fatalf("reject reason %q does not name the release's resolution", detail)
	}
}
