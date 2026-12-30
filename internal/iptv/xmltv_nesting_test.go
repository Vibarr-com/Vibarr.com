package iptv

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"
)

type countingReader struct {
	r io.Reader
	n int
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}

// A guide of tags that are never closed is refused early, before the rest of it is read.
func TestParseXMLTVStopsAtDeepNesting(t *testing.T) {
	now := time.Date(2026, 12, 21, 19, 30, 0, 0, time.UTC)
	doc := "<tv>" + strings.Repeat("<a>", 1_000_000)
	for name, in := range map[string][]byte{"plain": []byte(doc), "gzip": gz(doc)} {
		src := &countingReader{r: bytes.NewReader(in)}
		_, err := ParseXMLTV(src, now)
		if !errors.Is(err, ErrGuideNesting) {
			t.Fatalf("%s: got %v, want ErrGuideNesting", name, err)
		}
		if name == "plain" && src.n > 64<<10 {
			t.Fatalf("%s: read %d bytes before stopping", name, src.n)
		}
	}
}

// Tags nested a little deeper than usual, inside and outside a listing, do not trip the limit.
func TestParseXMLTVAllowsOrdinaryNesting(t *testing.T) {
	now := time.Date(2026, 12, 21, 19, 30, 0, 0, time.UTC)
	doc := `<tv><extra><a><b><c><d>x</d></c></b></a></extra>
<channel id="a"><display-name>Alpha</display-name><icon><size><w>1</w></size></icon></channel>
<programme start="20261221190000 +0000" stop="20261221200000 +0000" channel="a"><title>One</title>
<credits><actor><name><first>A</first></name></actor></credits></programme>
<programme start="20261221200000 +0000" stop="20261221210000 +0000" channel="a"><title>Two</title></programme></tv>`
	progs, err := ParseXMLTV(strings.NewReader(doc), now)
	if err != nil {
		t.Fatal(err)
	}
	if len(progs) != 2 || progs[0].Title != "One" || progs[1].Title != "Two" || progs[1].ChannelName != "Alpha" {
		t.Fatalf("got %+v", progs)
	}
}

// The table of channel names stops growing at its limit; a repeated channel is not counted twice.
func TestParseXMLTVLimitsChannelNames(t *testing.T) {
	now := time.Date(2026, 12, 21, 19, 30, 0, 0, time.UTC)
	old := maxXMLTVChannels
	maxXMLTVChannels = 3
	defer func() { maxXMLTVChannels = old }()

	channels := func(n int) string {
		var b strings.Builder
		for i := 0; i < n; i++ {
			fmt.Fprintf(&b, `<channel id="c%d"><display-name>Name %d</display-name></channel>`, i, i)
		}
		return b.String()
	}
	if _, err := ParseXMLTV(strings.NewReader("<tv>"+channels(3)+channels(3)+"</tv>"), now); err != nil {
		t.Fatalf("three channels listed twice: %v", err)
	}
	if _, err := ParseXMLTV(strings.NewReader("<tv>"+channels(4)+"</tv>"), now); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("four channels: got %v, want ErrTooLarge", err)
	}
}
