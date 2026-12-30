package iptv

import (
	"bytes"
	"testing"
	"time"
)

func FuzzParseM3U(f *testing.F) {
	f.Add([]byte("#EXTM3U x-tvg-url=\"http://guide.example/epg.xml\"\n#EXTINF:-1 tvg-id=\"one.us\" tvg-name=\"One\" tvg-logo=\"http://logo.example/1.png\" group-title=\"News\" tvg-chno=\"5\" tvg-shift=\"-1.5\",One HD\nhttp://stream.example/1.ts|User-Agent=x\n"))
	f.Add([]byte("#EXTM3U\r\n#EXTINF:0,\r\n#EXTVLCOPT:http-user-agent=x\r\nrtmp://a\r\n#EXTINF:-1 tvg-id=\"unterminated,Name\nhttp://b\n"))
	f.Add([]byte("#EXTINF:-1 tvg-shift=\"99999999999\",X\nhttp://c\n"))
	f.Add([]byte(""))
	f.Fuzz(func(t *testing.T, data []byte) {
		chans, err := ParseM3U(bytes.NewReader(data))
		if err != nil {
			return
		}
		if len(chans) > len(data) {
			t.Fatalf("%d channels from %d bytes", len(chans), len(data))
		}
	})
}

func FuzzParseXMLTV(f *testing.F) {
	f.Add([]byte(`<?xml version="1.0" encoding="UTF-8"?><tv><channel id="one.us"><display-name>One</display-name></channel><programme start="20261214180000 +0000" stop="20261214190000 +0000" channel="one.us"><title lang="en">News</title><sub-title>Late</sub-title><desc>Daily news</desc><category>News</category></programme></tv>`))
	f.Add([]byte(`<?xml version="1.0" encoding="ISO-8859-1"?><tv><programme start="20261214180000 EST" stop="2026121419" channel="x"><title>caf` + "\xe9" + `</title></programme></tv>`))
	f.Add([]byte{0x1f, 0x8b, 0x08, 0, 0, 0, 0, 0, 0, 0xff})
	f.Add([]byte(`<tv><programme start="" stop="" channel=""/></tv>`))
	f.Add([]byte(`<tv>`))
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	f.Fuzz(func(t *testing.T, data []byte) {
		_, _ = parseXMLTVCapped(bytes.NewReader(data), now, 1<<20)
	})
}

func FuzzParseXMLTVTime(f *testing.F) {
	for _, s := range []string{"20261214180000 +0000", "20261214180000 EST", "20261214180000", "202612141800", "2026121418", "20261214", "20261214180000 +99", "20261214180000 -2400", "", "x", "99999999999999 +0000"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		_, _ = ParseXMLTVTime(s)
	})
}
