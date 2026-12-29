package iptv

import (
	"strings"
	"testing"
	"time"
)

// Guides merged from several feeds list programmes that run into each other. The guide row shows one
// programme at a time, so each one ends where the next begins and a second listing for the same
// start is left out.
func TestParseXMLTVTrimsOverlappingProgrammes(t *testing.T) {
	now := time.Date(2026, 12, 21, 19, 30, 0, 0, time.UTC)
	doc := "<tv>\r\n" +
		"<channel id=\"a\"><display-name>Alpha</display-name></channel>\r\n" +
		"<programme start=\"20261221190000 +0000\" stop=\"20261221200000 +0000\" channel=\"a\"><title>One</title></programme>\r\n" +
		"<programme start=\"20261221203000 +0100\" stop=\"20261221213000 +0100\" channel=\"a\"><title>Overlap</title></programme>\r\n" +
		"<programme start=\"20261221200000 +0000\" stop=\"20261221210000 +0000\" channel=\"a\"><title>Two</title></programme>\r\n" +
		"<programme start=\"20261221210000 +0000\" stop=\"20261221220000 +0000\" channel=\"a\"><title>Three</title></programme>\r\n" +
		"<programme start=\"20261221210000 +0000\" stop=\"20261221213000 +0000\" channel=\"a\"><title>Other feed</title></programme>\r\n" +
		"<programme start=\"20261221193000 +0000\" stop=\"20261221203000 +0000\" channel=\"b\"><title>Elsewhere</title></programme>\r\n" +
		"</tv>\r\n"
	progs, err := ParseXMLTV(strings.NewReader(doc), now)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range progs {
		got = append(got, p.ChannelID+" "+p.Title+" "+p.Start.Format("15:04")+"-"+p.End.Format("15:04"))
	}
	want := []string{
		"a One 19:00-19:30",
		"a Overlap 19:30-20:00",
		"a Two 20:00-21:00",
		"a Three 21:00-22:00",
		"b Elsewhere 19:30-20:30",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
