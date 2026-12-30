package iptv

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestParseM3UStripsKodiPipeOptions(t *testing.T) {
	m3u := `#EXTM3U
#EXTINF:-1 tvg-id="news.us" group-title="News",World News HD
https://stream.example.com/live/news.m3u8?token=abc|User-Agent=VLC/3.0&Referer=https://portal.example.com/
#EXTINF:-1 tvg-id="sports.uk",Sports 1
http://provider.local:8080/live/user/pass/42|X-Forwarded-For=1.2.3.4
`
	chans, err := ParseM3U(strings.NewReader(m3u))
	if err != nil {
		t.Fatalf("ParseM3U: %v", err)
	}
	if len(chans) != 2 {
		t.Fatalf("expected 2 channels, got %d", len(chans))
	}
	if chans[0].StreamURL != "https://stream.example.com/live/news.m3u8?token=abc" {
		t.Fatalf("expected pipe options stripped preserving query, got %q", chans[0].StreamURL)
	}
	if chans[1].StreamURL != "http://provider.local:8080/live/user/pass/42" {
		t.Fatalf("expected pipe options stripped on extensionless URL, got %q", chans[1].StreamURL)
	}
}

func TestParseXMLTVTimeSupportsAbbreviatedTimezones(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"20261212190000 EST", "2026-12-13T00:00:00Z"},
		{"20260712190000 EDT", "2026-07-12T23:00:00Z"},
		{"20260712190000 PDT", "2026-07-13T02:00:00Z"},
		{"20260712200000 CEST", "2026-07-12T18:00:00Z"},
		{"20260712200000 BST", "2026-07-12T19:00:00Z"},
		{"20261212090000 JST", "2026-12-12T00:00:00Z"},
	}
	for _, tc := range cases {
		got, err := ParseXMLTVTime(tc.in)
		if err != nil {
			t.Fatalf("ParseXMLTVTime(%q) error: %v", tc.in, err)
		}
		if got.Format(time.RFC3339) != tc.want {
			t.Fatalf("ParseXMLTVTime(%q) = %s, want %s", tc.in, got.Format(time.RFC3339), tc.want)
		}
	}
}

func TestProxySniffsExtensionlessTextPlainHLSPlaylist(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("#EXTM3U\n#EXT-X-VERSION:3\n#EXTINF:4.0,\nseg001.ts\n"))
	}))
	defer upstream.Close()

	svc := &Service{
		streamClient: upstream.Client(),
		segAEAD:      newSegmentAEAD(),
		Now:          time.Now,
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/iptv/channels/99/stream?remux=0", nil)
	rec := httptest.NewRecorder()
	svc.ServeStream(rec, req, StreamTarget{ID: 99, URL: upstream.URL + "/live/user/pass/99"})

	if rec.Code != http.StatusOK {
		t.Fatalf("expected HTTP 200, got %d (%s)", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "mpegurl") {
		t.Fatalf("expected rewritten HLS content-type, got %q", ct)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "99?seg=") || strings.Contains(body, "seg001.ts") {
		t.Fatalf("expected segment URI rewritten with sealed token, got:\n%s", body)
	}
}
