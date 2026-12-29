package iptv

import (
	"context"
	"testing"
)

func TestNormalizeSourceURL(t *testing.T) {
	good := []struct {
		raw  string
		want string
	}{
		{"http://192.168.1.50:34400/lineup.m3u", "http://192.168.1.50:34400/lineup.m3u"},
		{"https://epg.example.com/guide.xml.gz", "https://epg.example.com/guide.xml.gz"},
		{"192.168.1.50:34400/lineup.m3u", "http://192.168.1.50:34400/lineup.m3u"},
		{"localhost:8080/playlist.m3u8", "http://localhost:8080/playlist.m3u8"},
		{"threadfin:34400/m3u/xteve.m3u", "http://threadfin:34400/m3u/xteve.m3u"},
		{"hdhomerun.local:5004/lineup.m3u", "http://hdhomerun.local:5004/lineup.m3u"},
		{"[::1]:8080/live.m3u", "http://[::1]:8080/live.m3u"},
		{"iptv.example.com/list.m3u8?token=abc", "https://iptv.example.com/list.m3u8?token=abc"},
		{"  epg.example.org:8443/guide.xml.gz  ", "https://epg.example.org:8443/guide.xml.gz"},
	}
	for _, tc := range good {
		got, err := NormalizeSourceURL(tc.raw)
		if err != nil {
			t.Errorf("NormalizeSourceURL(%q) unexpected error: %v", tc.raw, err)
			continue
		}
		if got != tc.want {
			t.Errorf("NormalizeSourceURL(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}

	bad := []string{
		"",
		"   ",
		"file:///etc/passwd",
		"javascript:alert(1)",
		"ftp://example.com/list.m3u",
		"//example.com/list.m3u",
		"/etc/passwd",
		"http://",
		"iptv.example.com/my list.m3u",
	}
	for _, raw := range bad {
		if got, err := NormalizeSourceURL(raw); err == nil {
			t.Errorf("NormalizeSourceURL(%q) = %q, want error", raw, got)
		}
	}
}

func TestAddAndUpdatePlaylistNormalizesBareHostURL(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()

	pl, err := svc.CreatePlaylist(ctx, SourceInput{
		Name: "LAN Tuner",
		URL:  "192.168.1.50:5004/lineup.m3u",
	})
	if err != nil {
		t.Fatalf("CreatePlaylist bare host: %v", err)
	}
	if pl.RedactedURL != "http://192.168.1.50:5004/lineup.m3u" {
		t.Fatalf("CreatePlaylist redacted URL = %q, want http://192.168.1.50:5004/lineup.m3u", pl.RedactedURL)
	}

	next := "epg.example.com/live.m3u8"
	updated, err := svc.UpdatePlaylist(ctx, pl.ID, SourcePatch{URL: &next})
	if err != nil {
		t.Fatalf("UpdatePlaylist bare host: %v", err)
	}
	if updated.RedactedURL != "https://epg.example.com/live.m3u8" {
		t.Fatalf("UpdatePlaylist redacted URL = %q, want https://epg.example.com/live.m3u8", updated.RedactedURL)
	}
}
