package iptv

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"
)

// A guide whose download stopped part-way says so in plain words, for plain and gzip files alike.
func TestParseXMLTVReportsIncompleteGuide(t *testing.T) {
	now := time.Date(2026, 12, 21, 19, 30, 0, 0, time.UTC)
	doc := `<tv><channel id="a"><display-name>Alpha</display-name></channel>
<programme start="20261221190000 +0000" stop="20261221200000 +0000" channel="a"><title>One</title></programme>
`
	whole := gz(doc + "</tv>")
	for name, in := range map[string][]byte{
		"plain, no closing tag": []byte(doc),
		"plain, cut mid-tag":    []byte(doc + `<programme start="2026122120`),
		"gzip, cut short":       whole[:len(whole)-12],
	} {
		_, err := ParseXMLTV(bytes.NewReader(in), now)
		if !errors.Is(err, ErrGuideIncomplete) {
			t.Errorf("%s: got %v, want ErrGuideIncomplete", name, err)
		}
	}
	if _, err := ParseXMLTV(strings.NewReader(doc+"</tv>"), now); err != nil {
		t.Fatalf("complete guide: %v", err)
	}
	if _, err := ParseXMLTV(strings.NewReader("<tv><channel id=\"a\"></wrong></tv>"), now); err == nil || errors.Is(err, ErrGuideIncomplete) {
		t.Fatalf("a malformed guide is not an incomplete one: %v", err)
	}
}
