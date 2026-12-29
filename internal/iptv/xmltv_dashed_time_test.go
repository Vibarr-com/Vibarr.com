package iptv

import (
	"strings"
	"testing"
	"time"
)

// Some guide makers write ISO-style times ("2026-12-21T20:00:00+01:00") in place of the compact
// XMLTV form. Their listings must load, not vanish.
func TestParseXMLTVAcceptsDashedTimes(t *testing.T) {
	want := time.Date(2026, 12, 21, 19, 0, 0, 0, time.UTC)
	for _, in := range []string{
		"2026-12-21T20:00:00+01:00",
		"2026-12-21T19:00:00Z",
		"2026-12-21T19:00:00",
		"2026-12-21 20:00:00 +0100",
		"2026-12-21 14:00:00 -05:00",
		"2026-12-21 19:00:00",
	} {
		got, err := ParseXMLTVTime(in)
		if err != nil || !got.Equal(want) {
			t.Errorf("%q: got %v, %v", in, got, err)
		}
	}
	for _, in := range []string{"2026-13-45T99:00:00Z", "tomorrow", "2026-12-21T19:00"} {
		if _, err := ParseXMLTVTime(in); err == nil {
			t.Errorf("%q: accepted", in)
		}
	}

	now := time.Date(2026, 12, 21, 19, 30, 0, 0, time.UTC)
	doc := `<tv><channel id="a"><display-name>Alpha</display-name></channel>
<programme start="2026-12-21T20:00:00+01:00" stop="2026-12-21T21:00:00+01:00" channel="a"><title>News</title></programme></tv>`
	progs, err := ParseXMLTV(strings.NewReader(doc), now)
	if err != nil || len(progs) != 1 || !progs[0].Start.Equal(want) || !progs[0].End.Equal(want.Add(time.Hour)) {
		t.Fatalf("got %+v, %v", progs, err)
	}
}
