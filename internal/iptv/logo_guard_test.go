package iptv

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestServeLogoKeepsPublicProvidersOffLocalAddresses(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	png := append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{1}, 32)...)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(png)
	}))
	defer up.Close()
	m3u := "#EXTM3U\n" +
		`#EXTINF:-1 tvg-logo="` + up.URL + `/a.png",public` + "\nhttp://tv.example/a.ts\n" +
		`#EXTINF:-1 tvg-logo="` + up.URL + `/b.png",local` + "\n" + up.URL + "/b.ts\n"
	pl, err := svc.CreatePlaylist(ctx, SourceInput{Name: "p", Content: m3u, Filename: "p.m3u"})
	if err != nil {
		t.Fatalf("CreatePlaylist: %v", err)
	}
	if _, err := svc.SyncPlaylist(ctx, pl.ID); err != nil {
		t.Fatalf("SyncPlaylist: %v", err)
	}
	chans, _ := svc.ListChannels(ctx, ChannelFilter{})
	ids := map[string]int64{}
	for _, c := range chans {
		ids[c.Name] = c.ID
	}
	serve := func(id int64) int {
		rec := httptest.NewRecorder()
		svc.ServeLogo(rec, httptest.NewRequest("GET", LogoPath(id), nil), id, false)
		return rec.Code
	}
	if code := serve(ids["public"]); code != http.StatusNotFound {
		t.Fatalf("public provider's logo on a local address: got %d, want 404", code)
	}
	if code := serve(ids["local"]); code != http.StatusOK {
		t.Fatalf("local tuner's own logo: got %d, want 200", code)
	}
}
